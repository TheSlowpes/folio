// Copyright 2026 Carlos Munoz and the Folio Authors
// SPDX-License-Identifier: Apache-2.0

package forms

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/carlos7ags/folio/content"
	"github.com/carlos7ags/folio/core"
	"github.com/carlos7ags/folio/document"
	"github.com/carlos7ags/folio/font"
	"github.com/carlos7ags/folio/reader"
)

type formPage struct {
	info      *reader.PageInfo
	resources *core.PdfDictionary
	group     core.PdfObject
	contents  []core.PdfObject
	widgets   []*widget
}

// readPages associates field widgets with their actual page annotations. Page
// content, resources, and transparency groups are carried into the output.
func (f *FlattenableForm) readPages(ctx context.Context) error {
	r := f.reader
	walk := objectBudget{r: r, visited: map[int]bool{}}
	placed := map[*widget]bool{}
	for i := range r.PageCount() {
		if err := ctx.Err(); err != nil {
			return err
		}
		p, err := r.Page(i)
		if err != nil || hasAny(
			p.Dict(),
			"AA",
			"UserUnit",
			"PresSteps",
			"VP",
		) || p.Rotate%90 != 0 {
			return errInvalidPDF
		}
		page := formPage{info: p, contents: []core.PdfObject{}, widgets: []*widget{}}
		if group := p.Dict().Get("Group"); group != nil {
			if !walk.check(ctx, group, 0) || !supportedPageGroup(r, group) {
				return errInvalidPDF
			}
			page.group = group
		}
		page.resources, err = inheritedResources(r, p.Dict())
		if err != nil || !walk.check(ctx, page.resources, 0) {
			return errInvalidPDF
		}
		if raw := p.Dict().Get("Contents"); raw != nil {
			resolved, err := r.ResolveObject(raw)
			if err != nil {
				return errInvalidPDF
			}
			if array, ok := resolved.(*core.PdfArray); ok {
				for _, obj := range array.All() {
					page.contents = append(page.contents, obj)
				}
			} else {
				page.contents = append(page.contents, raw)
			}
		}
		for _, obj := range page.contents {
			resolved, err := r.ResolveObject(obj)
			stream, ok := resolved.(*core.PdfStream)
			if err != nil || !ok || stream.Dict.Get("Filter") != nil || !walk.check(ctx, obj, 0) {
				return errInvalidPDF
			}
		}
		if raw := p.Dict().Get("Annots"); raw != nil {
			resolved, err := r.ResolveObject(raw)
			annots, ok := resolved.(*core.PdfArray)
			if err != nil || !ok {
				return errInvalidPDF
			}
			for _, obj := range annots.All() {
				w := f.widgets[pdfDict(r, obj)]
				if w == nil || placed[w] || !includes(p.VisibleBox(), w.rect) {
					return errFieldStyle
				}
				page.widgets = append(page.widgets, w)
				placed[w] = true
			}
		}
		f.pages = append(f.pages, page)
	}
	if len(placed) != len(f.widgets) {
		return errFieldStyle
	}
	return nil
}

// supportedPageGroup accepts only standard device blending spaces. Named
// resource spaces, calibrated spaces, and extensions need separate validation.
// The caller checks the entire object graph against the shared copy budget first.
func supportedPageGroup(r *reader.PdfReader, obj core.PdfObject) bool {
	d := pdfDict(r, obj)
	if d == nil {
		return false
	}
	subtype := false
	for key, raw := range d.All() {
		value, err := r.ResolveObject(raw)
		if err != nil {
			return false
		}
		switch key {
		case "Type":
			if pdfName(value) != "Group" {
				return false
			}
		case "S":
			if pdfName(value) != "Transparency" {
				return false
			}
			subtype = true
		case "CS":
			if !slices.Contains([]string{"DeviceGray", "DeviceRGB", "DeviceCMYK"}, pdfName(value)) {
				return false
			}
		case "I", "K":
			if _, ok := value.(*core.PdfBoolean); !ok {
				return false
			}
		default:
			return false
		}
	}
	return subtype
}

func inheritedResources(r *reader.PdfReader, d *core.PdfDictionary) (*core.PdfDictionary, error) {
	var res *core.PdfDictionary
	for range 64 {
		for _, name := range []string{"MediaBox", "CropBox", "BleedBox", "TrimBox", "ArtBox"} {
			if raw := d.Get(name); raw != nil {
				if _, direct := raw.(*core.PdfArray); !direct {
					return nil, errInvalidPDF
				}
				if _, valid := pdfBox(r, raw); !valid {
					return nil, errInvalidPDF
				}
			}
		}
		if raw := d.Get("Resources"); raw != nil && res == nil {
			res = pdfDict(r, raw)
			if res == nil {
				return nil, errInvalidPDF
			}
		}
		if d.Get("Parent") == nil {
			if res == nil {
				res = core.NewPdfDictionary()
			}
			return res, nil
		}
		d = pdfDict(r, d.Get("Parent"))
		if d == nil {
			break
		}
	}
	return nil, errInvalidPDF
}

// Bound Folio's recursive resource copy and reject any resource that would
// require external content. Indirect resource objects are copied only once.
type objectBudget struct {
	r       *reader.PdfReader
	visited map[int]bool
	nodes   int
}

// check rejects unsupported resources, traversal limit violations, and cycles.
func (b *objectBudget) check(ctx context.Context, obj core.PdfObject, depth int) bool {
	b.nodes++
	if depth > 48 || b.nodes > 30000 || ctx.Err() != nil {
		return false
	}
	switch v := obj.(type) {
	case *core.PdfIndirectReference:
		if complete, seen := b.visited[v.Num()]; seen {
			// A back edge can make Folio substitute a null placeholder.
			return complete
		}
		b.visited[v.Num()] = false
		res, err := b.r.ResolveObject(v)
		if err != nil || res == nil || !b.check(ctx, res, depth+1) {
			return false
		}
		b.visited[v.Num()] = true
		return true
	case *core.PdfDictionary:
		if pdfName(v.Get("Subtype")) == "PS" || pdfName(v.Get("Type")) == "Filespec" || hasAny(
			v,
			"OC",
			"Ref",
			"EmbeddedFiles",
		) {
			return false
		}
		for _, value := range v.All() {
			if !b.check(ctx, value, depth+1) {
				return false
			}
		}
	case *core.PdfArray:
		for _, value := range v.All() {
			if !b.check(ctx, value, depth+1) {
				return false
			}
		}
	case *core.PdfStream:
		if hasAny(
			v.Dict,
			"F",
			"FFilter",
			"FDecodeParms",
		) {
			return false
		}
		if filter := v.Dict.Get("Filter"); filter != nil {
			if pdfName(v.Dict.Get("Subtype")) != "Image" ||
				!slices.Contains([]string{"DCTDecode", "JPXDecode"}, pdfName(filter)) {
				return false
			}
		}
		return b.check(ctx, v.Dict, depth+1)
	}
	return true
}

type pageAppearance struct {
	content []byte
	faces   map[string]*font.Standard
}

// appearances validates template defaults when edits is nil and rejects unknown field IDs.
func (f *FlattenableForm) appearances(ctx context.Context, edits map[string]string) ([]pageAppearance, error) {
	values := make([]string, 0, len(f.fields))
	known := 0
	for _, field := range f.fields {
		value := field.Value
		if edit, ok := edits[field.ID]; ok {
			value = edit
			known++
		}
		if field.Kind == "checkbox" {
			if value != "yes" && value != "no" {
				return nil, &FieldValueError{field.ID, ErrInvalidCheckboxValue}
			}
		} else {
			// Check the byte bound before newline normalization can allocate.
			if len(value) > f.options.MaxAnswerRunes*4 {
				return nil, &FieldValueError{field.ID, ErrFieldValueTooLong}
			}
			value = strings.NewReplacer(
				"\r\n",
				"\n",
				"\r",
				"\n",
			).Replace(value)
			if len(value) > f.options.MaxAnswerRunes*4 || utf8.RuneCountInString(value) > field.MaxLength {
				return nil, &FieldValueError{field.ID, ErrFieldValueTooLong}
			}
			for _, char := range value {
				if (unicode.IsControl(char) && (char != '\n' || field.Kind != "multiline")) ||
					!font.CanEncodeWinAnsiRune(char) {
					return nil, &FieldValueError{field.ID, ErrUnprintableFieldValue}
				}
			}
		}
		values = append(values, value)
	}
	if known != len(edits) {
		return nil, ErrUnknownField
	}

	pages := make([]pageAppearance, 0, len(f.pages))
	for _, page := range f.pages {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		appearance := pageAppearance{faces: map[string]*font.Standard{}}
		sourceFonts := pdfDict(f.reader, page.resources.Get("Font"))
		ops := content.NewStream()
		for _, w := range page.widgets {
			field := f.fields[w.field]
			var resource string
			if w.face != nil {
				for n := 1; ; n++ {
					candidate := fmt.Sprintf("FlattenedField%d", n)
					if sourceFonts != nil && sourceFonts.Get(candidate) != nil {
						continue
					}
					if face := appearance.faces[candidate]; face == nil || face == w.face {
						resource = candidate
						appearance.faces[resource] = w.face
						break
					}
				}
			}
			if !w.draw(
				ops,
				resource,
				field.Kind,
				values[w.field],
			) {
				return nil, &FieldValueError{field.ID, ErrFieldValueDoesNotFit}
			}
		}
		appearance.content = ops.Bytes()
		pages = append(pages, appearance)
	}
	return pages, nil
}

// Flatten paints fresh appearances over the original page content without
// carrying interactive forms or annotations into the result. Omitted values
// retain their starting values. It does not change the original form.
func (f *FlattenableForm) Flatten(ctx context.Context, edits map[string]string) ([]byte, error) {
	appearances, err := f.appearances(ctx, edits)
	if err != nil {
		return nil, err
	}
	writer := document.NewWriter("1.7")
	copier := reader.NewCopier(f.reader, writer.AddObject)
	pages := core.NewPdfDictionary()
	pagesRef := writer.AddObject(pages)
	kids := core.NewPdfArray()
	for i, p := range f.pages {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page := core.NewPdfDictionary()
		page.Set("Type", core.NewPdfName("Page"))
		page.Set("Parent", pagesRef)
		page.Set("Rotate", core.NewPdfInteger(p.info.Rotate))
		if p.group != nil {
			group, err := copier.CopyObject(p.group)
			if err != nil {
				return nil, errInvalidPDF
			}
			page.Set("Group", group)
		}
		for _, box := range []struct {
			name string
			rect reader.Box
		}{
			{"MediaBox", p.info.MediaBox}, {"CropBox", p.info.CropBox}, {"TrimBox", p.info.TrimBox},
			{"BleedBox", p.info.BleedBox}, {"ArtBox", p.info.ArtBox},
		} {
			if !box.rect.IsZero() {
				page.Set(box.name, core.NewPdfArray(
					core.NewPdfReal(box.rect.X1),
					core.NewPdfReal(box.rect.Y1),
					core.NewPdfReal(box.rect.X2),
					core.NewPdfReal(box.rect.Y2),
				))
			}
		}
		resources := core.NewPdfDictionary()
		for key, obj := range p.resources.All() {
			if key == "Font" {
				continue
			}
			copied, err := copier.CopyObject(obj)
			if err != nil {
				return nil, errInvalidPDF
			}
			resources.Set(key, copied)
		}
		fonts := core.NewPdfDictionary()
		if source := pdfDict(f.reader, p.resources.Get("Font")); source != nil {
			copied, err := copier.CopyObject(source)
			if err != nil {
				return nil, errInvalidPDF
			}
			fonts = copied.(*core.PdfDictionary)
		}
		for name, face := range appearances[i].faces {
			fonts.Set(name, writer.AddObject(face.Dict()))
		}
		resources.Set("Font", fonts)
		page.Set("Resources", resources)

		content := core.NewPdfArray(writer.AddObject(core.NewPdfStream([]byte("q\n"))))
		for _, obj := range p.contents {
			copied, err := copier.CopyObject(obj)
			if err != nil {
				return nil, errInvalidPDF
			}
			if stream, ok := copied.(*core.PdfStream); ok {
				copied = writer.AddObject(stream)
			}
			content.Add(copied)
		}
		content.Add(writer.AddObject(core.NewPdfStream([]byte("\nQ\n"))))
		content.Add(writer.AddObject(core.NewPdfStreamCompressed(appearances[i].content)))
		page.Set("Contents", content)
		kids.Add(writer.AddObject(page))
	}
	pages.Set("Type", core.NewPdfName("Pages"))
	pages.Set("Kids", kids)
	pages.Set("Count", core.NewPdfInteger(kids.Len()))
	catalog := core.NewPdfDictionary()
	catalog.Set("Type", core.NewPdfName("Catalog"))
	catalog.Set("Pages", pagesRef)
	writer.SetRoot(writer.AddObject(catalog))
	out := &flattenedPDFBuffer{}
	if _, err := writer.WriteTo(out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

type flattenedPDFBuffer struct{ bytes.Buffer }

func (b *flattenedPDFBuffer) Write(p []byte) (int, error) {
	if len(p) > (12<<20)-b.Len() {
		return 0, ErrFlattenedPDFTooLarge
	}
	return b.Buffer.Write(p)
}

func includes(page, widget reader.Box) bool {
	return widget.X1 >= page.X1 && widget.Y1 >= page.Y1 && widget.X2 <= page.X2 && widget.Y2 <= page.Y2
}

// draw clips each widget to its own rectangle and keeps its declared
// background, solid border, font, text color and alignment.
func (w *widget) draw(out *content.Stream, resource, kind, value string) bool {
	width, height := w.rect.Width(), w.rect.Height()
	out.SaveState()
	defer out.RestoreState()
	out.ConcatMatrix(1, 0, 0, 1, w.rect.X1, w.rect.Y1)
	out.Rectangle(0, 0, width, height)
	out.ClipNonZero()
	out.EndPath()
	if len(w.background) != 0 {
		setWidgetColor(out, w.background, false)
		out.Rectangle(0, 0, width, height)
		out.Fill()
	}
	if len(w.border) != 0 && w.borderWidth > 0 {
		setWidgetColor(out, w.border, true)
		out.SetLineWidth(w.borderWidth)
		inset := w.borderWidth / 2
		out.Rectangle(inset, inset, width-w.borderWidth, height-w.borderWidth)
		out.Stroke()
	}
	if kind == "checkbox" {
		if value == "yes" {
			out.SetStrokeColorGray(0)
			out.SetLineWidth(1.3)
			out.MoveTo(width*.2, height*.5)
			out.LineTo(width*.42, height*.26)
			out.LineTo(width*.82, height*.8)
			out.Stroke()
		}
		return true
	}
	if value == "" {
		return true
	}

	margin := max(2, w.borderWidth+1)
	available := width - margin*2
	size := w.size
	if size == 0 {
		size = min(12, height-2*margin)
	}
	widths := font.StandardFontByteWidths(w.face.Name())
	for {
		lines := []string{value}
		if kind == "multiline" {
			lines = wrapLines(
				value,
				available,
				size,
				widths,
			)
		}
		if fits(
			lines,
			size,
			available,
			height-margin*2,
			widths,
		) {
			y := height/2 - size*.32
			if kind == "multiline" {
				y = height - margin - size*.8
			}
			out.BeginText()
			out.SetFont(resource, size)
			setWidgetColor(out, w.ink, false)
			for _, line := range lines {
				x := margin + float64(w.alignment)*(available-textWidth(widths, line, size))/2
				out.SetTextMatrix(1, 0, 0, 1, x, y)
				out.ShowTextHex([]byte(font.WinAnsiEncode(line)))
				y -= size * 1.2
			}
			out.EndText()
			return true
		}
		if w.size != 0 || size <= 6 {
			return false
		}
		size = max(6, size-.5)
	}
}

func fits(lines []string, size, width, height float64, widths []int) bool {
	if size <= 0 || float64(len(lines)-1)*size*1.2+size > height {
		return false
	}
	for _, line := range lines {
		if textWidth(widths, line, size) > width {
			return false
		}
	}
	return true
}

// wrapLines keeps explicit newlines and wraps at whitespace when possible.
func wrapLines(value string, width, size float64, widths []int) []string {
	lines := []string{}
	for _, paragraph := range strings.Split(value, "\n") {
		firstLine := len(lines)
		for rest := paragraph; rest != ""; {
			split := len(rest)
			var space int
			var used float64
			for i, r := range rest {
				if r == ' ' {
					space = i
				}
				used += textWidth(widths, string(r), size)
				if used > width && i > 0 {
					split = i
					if space > 0 {
						split = space
					}
					break
				}
			}
			if split == len(rest) {
				lines = append(lines, rest)
				break
			}
			if line := strings.TrimRight(rest[:split], " "); line != "" {
				lines = append(lines, line)
			}
			rest = strings.TrimLeft(rest[split:], " ")
		}
		if len(lines) == firstLine {
			lines = append(lines, "")
		}
	}
	return lines
}

func textWidth(widths []int, text string, size float64) float64 {
	var width int
	for _, char := range []byte(font.WinAnsiEncode(text)) {
		width += widths[char]
	}
	return float64(width) * size / 1000
}

func colorArray(r *reader.PdfReader, obj core.PdfObject) ([]float64, error) {
	obj, err := r.ResolveObject(obj)
	if err != nil {
		return nil, errFieldStyle
	}
	if obj == nil {
		return nil, nil
	}
	if _, null := obj.(*core.PdfNull); null {
		return nil, nil
	}
	arr, ok := obj.(*core.PdfArray)
	if !ok || (arr.Len() != 0 && arr.Len() != 1 && arr.Len() != 3 && arr.Len() != 4) {
		return nil, errFieldStyle
	}
	values := []float64{}
	for _, obj := range arr.All() {
		obj, err := r.ResolveObject(obj)
		if err != nil {
			return nil, errFieldStyle
		}
		n, ok := obj.(*core.PdfNumber)
		if !ok || !finite(n.FloatValue()) || n.FloatValue() < 0 || n.FloatValue() > 1 {
			return nil, errFieldStyle
		}
		values = append(values, n.FloatValue())
	}
	return values, nil
}

func setWidgetColor(out *content.Stream, values []float64, stroke bool) {
	switch len(values) {
	case 1:
		if stroke {
			out.SetStrokeColorGray(values[0])
		} else {
			out.SetFillColorGray(values[0])
		}
	case 3:
		if stroke {
			out.SetStrokeColorRGB(values[0], values[1], values[2])
		} else {
			out.SetFillColorRGB(values[0], values[1], values[2])
		}
	case 4:
		if stroke {
			out.SetStrokeColorCMYK(values[0], values[1], values[2], values[3])
		} else {
			out.SetFillColorCMYK(values[0], values[1], values[2], values[3])
		}
	}
}
