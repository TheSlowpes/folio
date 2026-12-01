// Copyright 2026 Carlos Munoz and the Folio Authors
// SPDX-License-Identifier: Apache-2.0

package forms

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"testing"
	"unicode/utf16"

	"github.com/carlos7ags/folio/core"
	"github.com/carlos7ags/folio/document"
)

func TestAcroFormDirectAndIndirectAttributes(t *testing.T) {
	const appearance = "/Helv 11 Tf 0 g"
	direct, err := ReadFlattenableForm(t.Context(), attributeFixture(
		t,
		false,
		appearance,
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	indirect, err := ReadFlattenableForm(t.Context(), attributeFixture(
		t,
		true,
		appearance,
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(direct.fields, indirect.fields) {
		t.Fatalf("indirect fields = %+v, want direct fields %+v", indirect.fields, direct.fields)
	}
	first, second := indirect.fields[0], indirect.fields[1]
	if first.ID != "group.with_current.current" || second.ID != "group.default" || !first.Required || first.MaxLength != 42 {
		t.Fatalf("indirect field names or flags lost: %+v", indirect.fields)
	}
	if first.Label != "Field current" || second.Label != "Field default" {
		t.Fatalf("indirect tooltip labels lost: %+v", indirect.fields)
	}
	if first.Value != "Prépared by García" {
		t.Fatalf("inherited current value lost to child default: %q", first.Value)
	}
	if second.Value != "Child default" {
		t.Fatalf("child default did not replace parent default: %q", second.Value)
	}
	if first.DefaultValue != "Child default" || !first.HasDefaultValue || second.DefaultValue != second.Value || !second.HasDefaultValue {
		t.Fatalf("defaults must remain separate from current values: %+v", indirect.fields)
	}
	pdf, err := indirect.Flatten(t.Context(), nil)
	if err != nil {
		t.Fatalf("could not preview decoded defaults: %v", err)
	}
	assertVisibleAnswers(t, pdf, first.Value, second.Value)
}

func TestAcroFormRejectsEncryptedPDF(t *testing.T) {
	for _, tc := range []struct{ name, password string }{
		{"password to open", "fixture-password"},
		{"permissions only", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := document.NewDocument(document.PageSizeA4)
			doc.AddPage()
			doc.SetEncryption(document.EncryptionConfig{
				Algorithm: document.EncryptAES128, UserPassword: tc.password, OwnerPassword: "fixture-owner",
				Permissions: core.PermPrint,
			})
			var pdf bytes.Buffer
			if _, err := doc.WriteTo(&pdf); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadFlattenableForm(t.Context(), pdf.Bytes()); !errors.Is(err, errInvalidPDF) {
				t.Fatalf("encrypted PDF returned %v, want errInvalidPDF before inspecting form fields", err)
			}
		})
	}
}

func TestAcroFormRejectsUnsupportedFontAfterValidSelection(t *testing.T) {
	_, err := ReadFlattenableForm(t.Context(), attributeFixture(
		t,
		false,
		"/Helv 11 Tf /Unsupported 12 Tf",
		nil,
	))
	if !errors.Is(err, errFieldStyle) {
		t.Fatalf("mixed font selection returned %v, want unsupported formatting", err)
	}
}

func TestFlattenablePDFTextDecoding(t *testing.T) {
	utf16Text := func(text string) string {
		data := []byte{0xfe, 0xff}
		for _, unit := range utf16.Encode([]rune(text)) {
			data = binary.BigEndian.AppendUint16(data, unit)
		}
		return string(data)
	}
	for _, test := range []struct{ name, raw, want string }{
		{"PDFDocEncoding", "\x80\x93\x94\xa0", "•ﬁﬂ€"},
		{"PDFDocEncoding accented text", "Garc\xeda", "García"},
		{"UTF16 accented text", utf16Text("García"), "García"},
		{"UTF16 language", utf16Text("\x1besMX\x1bGarcía"), "García"},
		{"incomplete language", utf16Text("García\x1bes"), "García\x1bes"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := pdfText(core.NewPdfLiteralString(test.raw)); got != test.want {
				t.Fatalf("pdfText = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAcroFormWidgetStyle(t *testing.T) {
	for _, storage := range []struct {
		name     string
		indirect bool
	}{{"direct", false}, {"indirect", true}} {
		t.Run(storage.name, func(t *testing.T) {
			for _, tc := range []struct {
				name, key string
				value     core.PdfObject
			}{
				{name: "print with zero-width border"},
				{"hidden", "F", core.NewPdfInteger(2)},
				{"rotated", "R", core.NewPdfInteger(90)},
				{"dashed", "S", core.NewPdfName("D")},
				{"too wide", "W", core.NewPdfInteger(20)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					pdf := attributeFixture(
						t,
						storage.indirect,
						"/Helv 11 Tf",
						func(w *core.PdfDictionary, wrap func(core.PdfObject) core.PdfObject) {
							mk, bs := core.NewPdfDictionary(), core.NewPdfDictionary()
							w.Set("F", wrap(core.NewPdfInteger(4)))
							mk.Set("R", wrap(core.NewPdfInteger(0)))
							mk.Set("BG", wrap(core.NewPdfArray(core.NewPdfReal(0.5))))
							mk.Set("BC", wrap(core.NewPdfArray(core.NewPdfInteger(0))))
							bs.Set("S", wrap(core.NewPdfName("S")))
							bs.Set("W", wrap(core.NewPdfInteger(0)))
							switch tc.key {
							case "F":
								w.Set(tc.key, wrap(tc.value))
							case "R":
								mk.Set(tc.key, wrap(tc.value))
							case "S", "W":
								bs.Set(tc.key, wrap(tc.value))
							}
							w.Set("MK", wrap(mk))
							w.Set("BS", wrap(bs))
						},
					)
					form, err := ReadFlattenableForm(t.Context(), pdf)
					if tc.key != "" {
						if !errors.Is(err, errFieldStyle) {
							t.Fatalf("got %v, want errFieldStyle", err)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					w := form.pages[0].widgets[0]
					if w.borderWidth != 0 || !slices.Equal(w.border, []float64{0}) || !slices.Equal(w.background, []float64{0.5}) {
						t.Fatalf(
							"widget width = %v, border = %v, fill = %v; want zero width with black border and gray fill",
							w.borderWidth,
							w.border,
							w.background,
						)
					}
				})
			}
		})
	}
}

func attributeFixture(t *testing.T, indirect bool, appearance string, configureWidget func(*core.PdfDictionary, func(core.PdfObject) core.PdfObject), configurePage ...func(*core.PdfDictionary)) []byte {
	t.Helper()
	writer := document.NewWriter("1.7")
	value := func(obj core.PdfObject) core.PdfObject {
		if indirect {
			return writer.AddObject(obj)
		}
		return obj
	}

	page, pages, catalog, form := core.NewPdfDictionary(), core.NewPdfDictionary(), core.NewPdfDictionary(), core.NewPdfDictionary()
	pageRef, pagesRef := writer.AddObject(page), writer.AddObject(pages)
	page.Set("Type", core.NewPdfName("Page"))
	page.Set("Parent", pagesRef)
	page.Set("MediaBox", core.NewPdfArray(
		core.NewPdfInteger(0),
		core.NewPdfInteger(0),
		core.NewPdfInteger(500),
		core.NewPdfInteger(500),
	))
	for _, configure := range configurePage {
		configure(page)
	}
	pages.Set("Type", core.NewPdfName("Pages"))
	pages.Set("Count", core.NewPdfInteger(1))
	pages.Set("Kids", core.NewPdfArray(pageRef))
	catalog.Set("Type", core.NewPdfName("Catalog"))
	catalog.Set("Pages", pagesRef)
	catalog.Set("AcroForm", writer.AddObject(form))
	writer.SetRoot(writer.AddObject(catalog))

	fields := core.NewPdfArray()
	kids := core.NewPdfArray()
	group := core.NewPdfDictionary()
	group.Set("T", value(core.NewPdfLiteralString("group")))
	group.Set("DV", value(core.NewPdfLiteralString("Parent default")))
	group.Set("Kids", kids)
	groupRef := writer.AddObject(group)
	for i, name := range []string{"current", "default"} {
		widget := core.NewPdfDictionary()
		widget.Set("T", value(core.NewPdfLiteralString(name)))
		widget.Set("TU", value(core.NewPdfLiteralString("Field "+name)))
		widget.Set("Subtype", core.NewPdfName("Widget"))
		widget.Set("FT", value(core.NewPdfName("Tx")))
		widget.Set("Ff", value(core.NewPdfInteger(2)))
		widget.Set("MaxLen", value(core.NewPdfInteger(42)))
		widget.Set("Q", value(core.NewPdfInteger(2)))
		widget.Set("DA", value(core.NewPdfLiteralString(appearance)))
		widget.Set("DV", value(core.NewPdfLiteralString("Child default")))
		bottom := 420 - 40*i
		widget.Set("Rect", core.NewPdfArray(
			core.NewPdfInteger(30),
			core.NewPdfInteger(bottom),
			core.NewPdfInteger(400),
			core.NewPdfInteger(bottom+30),
		))
		if configureWidget != nil {
			configureWidget(widget, value)
		}
		ref := writer.AddObject(widget)
		fields.Add(ref)
		if i == 0 {
			data := []byte{0xfe, 0xff}
			for _, unit := range utf16.Encode([]rune("\x1bfr\x1bPrépared by \x1besMX\x1bGarcía")) {
				data = binary.BigEndian.AppendUint16(data, unit)
			}
			parent := core.NewPdfDictionary()
			parent.Set("T", value(core.NewPdfLiteralString("with_current")))
			parent.Set("V", value(core.NewPdfHexString(string(data))))
			parent.Set("Kids", core.NewPdfArray(ref))
			parent.Set("Parent", groupRef)
			parentRef := writer.AddObject(parent)
			widget.Set("Parent", parentRef)
			kids.Add(parentRef)
		} else {
			widget.Set("Parent", groupRef)
			kids.Add(ref)
		}
	}
	form.Set("Fields", core.NewPdfArray(groupRef))
	page.Set("Annots", fields)
	var pdf bytes.Buffer
	if _, err := writer.WriteTo(&pdf); err != nil {
		t.Fatal(err)
	}
	return pdf.Bytes()
}
