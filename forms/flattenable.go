// Copyright 2026 Carlos Munoz and the Folio Authors
// SPDX-License-Identifier: Apache-2.0

package forms

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/carlos7ags/folio/core"
	"github.com/carlos7ags/folio/font"
	"github.com/carlos7ags/folio/reader"
)

// Default limits used by ReadFlattenableForm and zero-valued FlattenableOptions.
const (
	DefaultMaxFields      = 200
	DefaultMaxAnswerRunes = 4000
)

// FlattenableOptions bounds field traversal and text values. Zero uses the
// corresponding DefaultMax constant. Negative values are invalid. Positive
// values may raise or lower these limits; parser, page, copy, and output limits
// remain fixed. Text limits count Unicode code points, not bytes.
type FlattenableOptions struct {
	MaxFields      int
	MaxAnswerRunes int
}

func (o FlattenableOptions) normalized() (FlattenableOptions, error) {
	maxInt := int(^uint(0) >> 1)
	if o.MaxFields < 0 || o.MaxFields > maxInt/4 || o.MaxAnswerRunes < 0 || o.MaxAnswerRunes > maxInt/4 {
		return FlattenableOptions{}, ErrInvalidFlattenableOptions
	}
	if o.MaxFields == 0 {
		o.MaxFields = DefaultMaxFields
	}
	if o.MaxAnswerRunes == 0 {
		o.MaxAnswerRunes = DefaultMaxAnswerRunes
	}
	return o, nil
}

var (
	ErrInvalidFormPDF   = errors.New("forms: invalid, protected, or unsupported PDF")
	ErrNoFillableFields = errors.New("forms: no fillable fields")
	ErrUnsupportedField = errors.New("forms: unsupported AcroForm field")
	ErrUnsupportedStyle = errors.New("forms: unsupported AcroForm field formatting")
	errInvalidPDF       = ErrInvalidFormPDF
	errNoFields         = ErrNoFillableFields
	errFieldType        = ErrUnsupportedField
	errFieldStyle       = ErrUnsupportedStyle
)

// FlattenableField describes an editable field read from an existing PDF.
// Checkbox values are "yes" or "no".
type FlattenableField struct {
	ID       string
	Label    string
	Kind     string
	Required bool
	Value    string // effective starting value from /V, or /DV when /V is absent
	// DefaultValue is the inherited /DV, independent of the effective starting
	// Value from /V or, when /V is absent, /DV. HasDefaultValue distinguishes an
	// absent default from an explicitly empty default.
	DefaultValue    string
	HasDefaultValue bool
	MaxLength       int // effective text limit, the smaller of caller limit and /MaxLen
}

// FlattenableForm is an existing form whose values can be painted into pages.
type FlattenableForm struct {
	reader  *reader.PdfReader
	fields  []FlattenableField
	widgets map[*core.PdfDictionary]*widget
	pages   []formPage
	options FlattenableOptions
}

type widget struct {
	field       int
	rect        reader.Box
	face        *font.Standard
	size        float64
	alignment   int
	ink         []float64
	background  []float64
	border      []float64
	borderWidth float64
}

// ReadFlattenableForm accepts only supported fields whose widgets each appear once
// in the page annotations, fit inside the visible page, and can render their
// starting values without clipping. Text values must be PDF strings, not
// streams. Text appearances use Latin standard fonts with WinAnsi encoding.
func ReadFlattenableForm(ctx context.Context, data []byte) (*FlattenableForm, error) {
	return ReadFlattenableFormWithOptions(ctx, data, FlattenableOptions{})
}

// ReadFlattenableFormWithOptions reads a form with caller-selected field and
// answer limits. It never truncates values to satisfy a limit.
func ReadFlattenableFormWithOptions(ctx context.Context, data []byte, options FlattenableOptions) (*FlattenableForm, error) {
	options, err := options.normalized()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r, err := reader.ParseWithOptions(data, reader.ReadOptions{
		Strictness: reader.StrictnessStrict, MaxPages: 40, MaxCache: 6000,
		MemoryLimits: reader.MemoryLimits{
			MaxStreamSize: 12 << 20, MaxTotalAlloc: 32 << 20, MaxObjectCount: 6000,
		},
	})
	if err != nil || r.PageCount() == 0 || r.Version() >= "2" || hasAny(
		r.Catalog(),
		"OCProperties",
		"NeedsRendering",
		"Perms",
		"OpenAction",
		"AA",
		"Names",
		"AF",
	) {
		return nil, errInvalidPDF
	}
	form := pdfDict(r, r.Catalog().Get("AcroForm"))
	if form == nil {
		return nil, errNoFields
	}
	if hasAny(
		form,
		"XFA",
		"CO",
		"SigFlags",
	) {
		return nil, errFieldType
	}
	fields, _ := r.ResolveObject(form.Get("Fields"))
	roots, ok := fields.(*core.PdfArray)
	if !ok || roots.Len() == 0 {
		return nil, errNoFields
	}
	result := &FlattenableForm{
		reader: r, fields: []FlattenableField{}, widgets: map[*core.PdfDictionary]*widget{},
		pages:   make([]formPage, 0, r.PageCount()),
		options: options,
	}
	seen := map[*core.PdfDictionary]bool{}
	ids := map[string]bool{}
	var visit func(*core.PdfDictionary, string, fieldAttrs, int) error
	visit = func(dict *core.PdfDictionary, prefix string, attrs fieldAttrs, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if dict == nil || seen[dict] || depth > 16 || len(seen) >= options.MaxFields*4 {
			return errFieldType
		}
		seen[dict] = true
		if hasAny(
			dict,
			"A",
			"AA",
			"RV",
		) {
			return errFieldType
		}
		rawName, err := r.ResolveObject(dict.Get("T"))
		name := pdfText(rawName)
		if err != nil || name == "" || strings.Contains(name, ".") || len(name) > 150 {
			return errFieldType
		}
		id := prefix + name
		attrs, err = attrs.apply(r, dict)
		if err != nil {
			return err
		}

		widgets := []*core.PdfDictionary{}
		if pdfName(dict.Get("Subtype")) == "Widget" {
			widgets = append(widgets, dict)
		}
		var childFields int
		if obj := dict.Get("Kids"); obj != nil {
			resolved, err := r.ResolveObject(obj)
			children, ok := resolved.(*core.PdfArray)
			if err != nil || !ok || children.Len() > options.MaxFields*4 {
				return errFieldType
			}
			for _, obj := range children.All() {
				child := pdfDict(r, obj)
				if child == nil {
					return errFieldType
				}
				if pdfName(child.Get("Subtype")) == "Widget" && child.Get("T") == nil {
					widgets = append(widgets, child)
				} else {
					childFields++
					if err := visit(
						child,
						id+".",
						attrs,
						depth+1,
					); err != nil {
						return err
					}
				}
			}
		}
		if childFields != 0 && len(widgets) == 0 {
			return nil
		}
		if len(result.fields) >= options.MaxFields {
			return ErrTooManyFields
		}
		if childFields != 0 || len(widgets) == 0 || ids[id] {
			return errFieldType
		}
		tooltip, _ := r.ResolveObject(dict.Get("TU"))
		field, err := attrs.field(id, pdfText(tooltip), options.MaxAnswerRunes)
		if err != nil {
			return err
		}
		for _, node := range widgets {
			if len(result.widgets) >= options.MaxFields*4 || result.widgets[node] != nil {
				return errFieldType
			}
			w, err := readWidget(
				r,
				form,
				node,
				attrs,
				len(result.fields),
			)
			if err != nil {
				return err
			}
			result.widgets[node] = w
		}
		ids[id] = true
		result.fields = append(result.fields, field)
		return nil
	}
	defaults, err := (fieldAttrs{}).apply(r, form)
	if err != nil {
		return nil, err
	}
	for _, entry := range roots.All() {
		if err := visit(
			pdfDict(r, entry),
			"",
			defaults,
			0,
		); err != nil {
			return nil, err
		}
	}
	if err := result.readPages(ctx); err != nil {
		return nil, err
	}
	// Reject templates whose starting answers cannot be laid out. Later edits
	// get a field-specific error rather than being clipped or silently changed.
	if _, err := result.appearances(ctx, nil); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.Join(errFieldStyle, err)
	}
	return result, nil
}

// Fields returns a copy of the editable field metadata in document order.
func (f *FlattenableForm) Fields() []FlattenableField {
	return slices.Clone(f.fields)
}

// fieldAttrs contains the AcroForm entries that may inherit from a parent.
type fieldAttrs struct {
	kind         string
	flags        int
	maxLength    int
	alignment    int
	da           string
	value        core.PdfObject
	defaultValue core.PdfObject
}

func (a fieldAttrs) apply(r *reader.PdfReader, d *core.PdfDictionary) (fieldAttrs, error) {
	var invalid bool
	get := func(key string) core.PdfObject {
		value, err := r.ResolveObject(d.Get(key))
		if err != nil {
			invalid = true
		}
		// A null dictionary entry is absent, including for inherited values.
		if _, null := value.(*core.PdfNull); null {
			return nil
		}
		return value
	}
	if v := get("FT"); v != nil {
		a.kind = pdfName(v)
	}
	if n, ok := get("Ff").(*core.PdfNumber); ok {
		a.flags = n.IntValue()
	}
	if n, ok := get("MaxLen").(*core.PdfNumber); ok {
		a.maxLength = n.IntValue()
	}
	if n, ok := get("Q").(*core.PdfNumber); ok {
		a.alignment = n.IntValue()
	}
	if v, ok := get("DA").(*core.PdfString); ok {
		a.da = v.Text()
	}
	if v := get("V"); v != nil {
		a.value = v
	}
	if v := get("DV"); v != nil {
		a.defaultValue = v
	}
	if invalid {
		return fieldAttrs{}, errFieldType
	}
	return a, nil
}

func (a fieldAttrs) field(id, label string, maxAnswerRunes int) (FlattenableField, error) {
	if label == "" {
		start := strings.NewReplacer(
			".",
			" ",
			"_",
			" ",
			"-",
			" ",
		).Replace(id)
		runes := []rune(start)
		runes[0] = unicode.ToUpper(runes[0])
		label = string(runes)
	}
	flags := FieldFlags(a.flags)
	if int(flags) != a.flags {
		return FlattenableField{}, errFieldType
	}
	f := FlattenableField{ID: id, Label: label, Required: flags&FlagRequired != 0}
	f.HasDefaultValue = a.defaultValue != nil
	value := a.value
	if value == nil {
		value = a.defaultValue
	}
	switch {
	case a.kind == "Tx" && flags & ^(FlagRequired|FlagNoExport|FlagMultiline|FlagDoNotSpellCheck|FlagDoNotScroll) == 0:
		for _, obj := range []core.PdfObject{value, a.defaultValue} {
			if obj != nil {
				if _, ok := obj.(*core.PdfString); !ok {
					return FlattenableField{}, &FieldValueError{id, fmt.Errorf("%w: text values must be strings; stream values are unsupported", errFieldType)}
				}
			}
		}
		f.Kind = "text"
		if flags&FlagMultiline != 0 {
			f.Kind = "multiline"
		}
		f.Value = pdfText(value)
		f.DefaultValue = pdfText(a.defaultValue)
		f.MaxLength = maxAnswerRunes
		if a.maxLength > 0 {
			f.MaxLength = min(maxAnswerRunes, a.maxLength)
		}
	case a.kind == "Btn" && flags & ^(FlagRequired|FlagNoExport) == 0:
		f.Kind = "checkbox"
		f.Value = checkboxValue(value)
		if f.HasDefaultValue {
			f.DefaultValue = checkboxValue(a.defaultValue)
		}
	default:
		return FlattenableField{}, errFieldType
	}
	return f, nil
}

func checkboxValue(value core.PdfObject) string {
	name := pdfName(value)
	if name == "" {
		// The form builder writes the current checkbox state as a string.
		name = pdfText(value)
	}
	if name != "" && name != "Off" {
		return "yes"
	}
	return "no"
}

// readWidget accepts ordinary rectangles, the Print flag, optional fill and
// solid borders, and text alignment. Checkbox marks are generated afresh.
func readWidget(r *reader.PdfReader, form, node *core.PdfDictionary, attrs fieldAttrs, field int) (*widget, error) {
	var invalid bool
	resolve := func(obj core.PdfObject) core.PdfObject {
		value, err := r.ResolveObject(obj)
		if err != nil {
			invalid = true
		}
		return value
	}
	flags, _ := resolve(node.Get("F")).(*core.PdfNumber)
	if hasAny(
		node,
		"A",
		"AA",
		"OC",
		"Border",
	) || flags != nil && flags.IntValue() & ^4 != 0 {
		return nil, errFieldStyle
	}
	rect, ok := pdfBox(r, node.Get("Rect"))
	if !ok || rect.Width() < 5 || rect.Height() < 5 {
		return nil, errFieldStyle
	}
	attrs, err := attrs.apply(r, node)
	if err != nil {
		return nil, err
	}
	w := &widget{field: field, rect: rect, alignment: attrs.alignment}
	if mk, _ := resolve(node.Get("MK")).(*core.PdfDictionary); mk != nil {
		if hasAny(
			mk,
			"RC",
			"AC",
			"I",
			"RI",
			"IX",
			"IF",
			"TP",
		) || attrs.kind != "Btn" && mk.Get("CA") != nil {
			return nil, errFieldStyle
		}
		if rotation, _ := resolve(mk.Get("R")).(*core.PdfNumber); rotation != nil && rotation.IntValue() != 0 {
			return nil, errFieldStyle
		}
		w.background, err = colorArray(r, mk.Get("BG"))
		if err != nil {
			return nil, err
		}
		w.border, err = colorArray(r, mk.Get("BC"))
		if err != nil {
			return nil, err
		}
		if len(w.border) != 0 {
			w.borderWidth = 1
		}
	}
	if border, _ := resolve(node.Get("BS")).(*core.PdfDictionary); border != nil {
		if style := pdfName(resolve(border.Get("S"))); style != "" && style != "S" {
			return nil, errFieldStyle
		}
		if n, ok := resolve(border.Get("W")).(*core.PdfNumber); ok {
			w.borderWidth = n.FloatValue()
		}
	}
	if invalid || w.borderWidth < 0 || !finite(w.borderWidth) || 2*w.borderWidth+4 >= min(rect.Width(), rect.Height()) {
		return nil, errFieldStyle
	}
	if attrs.kind == "Btn" {
		// Standard two-state buttons can have any on-state name; the stored
		// The value determines the initial state; the mark is drawn afresh.
		return w, nil
	}
	if attrs.alignment < 0 || attrs.alignment > 2 {
		return nil, errFieldStyle
	}
	face, size, ink, err := readDefaultAppearance(r, form, attrs.da)
	w.face, w.size, w.ink = face, size, ink
	return w, err
}

// readDefaultAppearance accepts standard font selection (Tf) and gray, RGB,
// or CMYK fill color (g, rg, k). An empty appearance uses black, auto-sized Helvetica.
func readDefaultAppearance(r *reader.PdfReader, form *core.PdfDictionary, da string) (*font.Standard, float64, []float64, error) {
	if da == "" {
		return font.Helvetica, 0, []float64{0}, nil
	}
	var face *font.Standard
	var size float64
	ink := []float64{0}
	args := []string{}
	for _, part := range strings.Fields(da) {
		switch part {
		case "Tf":
			if len(args) != 2 || !strings.HasPrefix(args[0], "/") {
				return nil, 0, nil, errFieldStyle
			}
			candidateSize, err := strconv.ParseFloat(args[1], 64)
			if err != nil || !finite(candidateSize) || candidateSize < 0 {
				return nil, 0, nil, errFieldStyle
			}
			name := strings.TrimPrefix(args[0], "/")
			if resources := pdfDict(r, form.Get("DR")); resources != nil {
				if fonts := pdfDict(r, resources.Get("Font")); fonts != nil {
					if definition := pdfDict(r, fonts.Get(name)); definition != nil {
						name = pdfName(definition.Get("BaseFont"))
					}
				}
			}
			if name == "Helv" {
				name = "Helvetica"
			}
			// The appearance writer encodes and measures text as WinAnsi.
			if name == "Symbol" || name == "ZapfDingbats" {
				return nil, 0, nil, errFieldStyle
			}
			var candidate *font.Standard
			for _, standard := range font.StandardFonts() {
				if standard.Name() == name && font.StandardFontByteWidths(name) != nil {
					candidate = standard
					break
				}
			}
			if candidate == nil {
				return nil, 0, nil, errFieldStyle
			}
			face, size = candidate, candidateSize
			args = args[:0]
		case "g", "rg", "k":
			dimensions := map[string]int{"g": 1, "rg": 3, "k": 4}
			if len(args) != dimensions[part] {
				return nil, 0, nil, errFieldStyle
			}
			values := make([]float64, 0, len(args))
			for _, arg := range args {
				n, err := strconv.ParseFloat(arg, 64)
				if err != nil || !finite(n) || n < 0 || n > 1 {
					return nil, 0, nil, errFieldStyle
				}
				values = append(values, n)
			}
			ink = values
			args = args[:0]
		default:
			args = append(args, part)
		}
	}
	if face == nil || len(args) != 0 {
		return nil, 0, nil, errFieldStyle
	}
	return face, size, ink, nil
}

func pdfDict(r *reader.PdfReader, obj core.PdfObject) *core.PdfDictionary {
	value, _ := r.ResolveObject(obj)
	dict, _ := value.(*core.PdfDictionary)
	return dict
}

func pdfBox(r *reader.PdfReader, obj core.PdfObject) (reader.Box, bool) {
	value, _ := r.ResolveObject(obj)
	arr, ok := value.(*core.PdfArray)
	if !ok || arr.Len() != 4 {
		return reader.Box{}, false
	}
	var coords [4]float64
	for i, v := range arr.All() {
		n, ok := v.(*core.PdfNumber)
		if !ok || !finite(n.FloatValue()) || math.Abs(n.FloatValue()) > 14400 {
			return reader.Box{}, false
		}
		coords[i] = n.FloatValue()
	}
	return reader.Box{X1: coords[0], Y1: coords[1], X2: coords[2], Y2: coords[3]}, coords[0] < coords[2] && coords[1] < coords[3]
}

func pdfName(object core.PdfObject) string {
	if n, ok := object.(*core.PdfName); ok {
		return n.Value
	}
	return ""
}

func pdfText(object core.PdfObject) string {
	s, ok := object.(*core.PdfString)
	if !ok {
		return ""
	}
	b := []byte(s.Text())
	if len(b)%2 == 0 && bytes.HasPrefix(b, []byte{0xfe, 0xff}) {
		runes := make([]uint16, 0, len(b)/2-1)
		for i := 2; i < len(b); i += 2 {
			unit := binary.BigEndian.Uint16(b[i : i+2])
			if unit == 0x1b {
				if size := pdfLanguageTag(b[i+2:]); size != 0 {
					i += size
					continue
				}
			}
			runes = append(runes, unit)
		}
		return string(utf16.Decode(runes))
	}
	// PDFDocEncoding differs from Latin-1 in these ranges (ISO 32000,
	// Annex D). The other printable bytes use their Latin-1 code point.
	special := []rune("•†‡…—–ƒ⁄‹›−‰„“”‘’‚™ﬁﬂŁŒŠŸŽıłœšž�€")
	accents := []rune("˘ˇˆ˙˝˛˚˜")
	var text strings.Builder
	for _, char := range b {
		switch {
		case char >= 0x80 && char <= 0xA0:
			text.WriteRune(special[char-0x80])
		case char >= 0x18 && char <= 0x1F:
			text.WriteRune(accents[char-0x18])
		case char == 0x7f || char == 0xad:
			text.WriteRune(unicode.ReplacementChar)
		default:
			text.WriteRune(rune(char))
		}
	}
	return text.String()
}

// PDF 1.7 brackets its language and optional country codes with U+001B.
// Skip only a complete tag so a malformed escape cannot swallow visible text.
func pdfLanguageTag(data []byte) int {
	for i := 0; i < 10 && i+2 <= len(data); i += 2 {
		c := binary.BigEndian.Uint16(data[i : i+2])
		if c == 0x1b && (i == 4 || i == 8) {
			return i + 2
		}
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			break
		}
	}
	return 0
}

func hasAny(d *core.PdfDictionary, keys ...string) bool {
	for _, key := range keys {
		if d.Get(key) != nil {
			return true
		}
	}
	return false
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }
