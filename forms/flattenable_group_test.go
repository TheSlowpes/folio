// Copyright 2026 Carlos Munoz and the Folio Authors
// SPDX-License-Identifier: Apache-2.0

package forms

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/carlos7ags/folio/core"
	"github.com/carlos7ags/folio/reader"
)

func TestFlattenablePageTransparencyGroup(t *testing.T) {
	for _, indirect := range []bool{false, true} {
		for _, space := range []string{"", "DeviceGray", "DeviceRGB", "DeviceCMYK"} {
			t.Run(fmt.Sprintf("indirect=%t/space=%s", indirect, space), func(t *testing.T) {
				pdf := pageGroupFixture(t, indirect, func(wrap func(core.PdfObject) core.PdfObject) core.PdfObject {
					group := core.NewPdfDictionary()
					group.Set("S", wrap(core.NewPdfName("Transparency")))
					if space != "" {
						group.Set("Type", wrap(core.NewPdfName("Group")))
						group.Set("CS", wrap(core.NewPdfName(space)))
					}
					return wrap(group)
				})
				form, err := ReadFlattenableFormWithOptions(t.Context(), pdf, FlattenableOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if len(form.Fields()) != 2 {
					t.Fatalf("fields = %d, want 2", len(form.Fields()))
				}
				flattened, err := form.Flatten(t.Context(), map[string]string{
					"group.with_current.current": "Edited answer",
				})
				if err != nil {
					t.Fatal(err)
				}
				assertVisibleAnswers(t, flattened, "Edited answer", "Child default")
				result, err := reader.Parse(flattened)
				if err != nil {
					t.Fatal(err)
				}
				page, err := result.Page(0)
				if err != nil {
					t.Fatal(err)
				}
				group := pdfDict(result, page.Dict().Get("Group"))
				if group == nil || !supportedPageGroup(result, group) {
					t.Fatal("output lost the transparency group")
				}
				for key, raw := range pdfDict(form.reader, form.pages[0].group).All() {
					before, _ := form.reader.ResolveObject(raw)
					after, err := result.ResolveObject(group.Get(key))
					if err != nil || !reflect.DeepEqual(before, after) {
						t.Errorf("group %s = %v, want %v, error %v", key, after, before, err)
					}
				}
				if result.Catalog().Get("AcroForm") != nil || page.Dict().Get("Annots") != nil {
					t.Fatal("flattened output still has interactive fields")
				}
			})
		}
	}
}

func TestFlattenablePageGroupFlags(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		for _, knockout := range []bool{false, true} {
			t.Run(fmt.Sprintf("isolated=%t/knockout=%t", isolated, knockout), func(t *testing.T) {
				pdf := pageGroupFixture(t, true, func(wrap func(core.PdfObject) core.PdfObject) core.PdfObject {
					group := core.NewPdfDictionary()
					group.Set("S", core.NewPdfName("Transparency"))
					group.Set("I", wrap(core.NewPdfBoolean(isolated)))
					group.Set("K", wrap(core.NewPdfBoolean(knockout)))
					return wrap(group)
				})
				form, err := ReadFlattenableForm(t.Context(), pdf)
				if err != nil {
					t.Fatal(err)
				}
				flattened, err := form.Flatten(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				result, err := reader.Parse(flattened)
				if err != nil {
					t.Fatal(err)
				}
				page, err := result.Page(0)
				if err != nil {
					t.Fatal(err)
				}
				group := pdfDict(result, page.Dict().Get("Group"))
				for key, want := range map[string]bool{"I": isolated, "K": knockout} {
					value, err := result.ResolveObject(group.Get(key))
					flag, ok := value.(*core.PdfBoolean)
					if err != nil || !ok || flag.Bool() != want {
						t.Errorf("group %s = %v, want %t, error %v", key, value, want, err)
					}
				}
			})
		}
	}
}

func TestFlattenableRejectsUnsupportedPageGroup(t *testing.T) {
	for _, indirect := range []bool{false, true} {
		for _, tc := range []struct {
			name, key string
			value     core.PdfObject
		}{
			{"not a dictionary", "", core.NewPdfName("Transparency")},
			{"stream", "", core.NewPdfStream(nil)},
			{"missing subtype", "", core.NewPdfDictionary()},
			{"wrong subtype", "S", core.NewPdfName("Other")},
			{"wrong type", "Type", core.NewPdfName("Other")},
			{"named color space", "CS", core.NewPdfName("CustomRGB")},
			{"pattern color space", "CS", core.NewPdfName("Pattern")},
			{"color space array", "CS", core.NewPdfArray(core.NewPdfName("ICCBased"))},
			{"null color space", "CS", core.NewPdfNull()},
			{"invalid isolation", "I", core.NewPdfInteger(1)},
			{"invalid knockout", "K", core.NewPdfLiteralString("false")},
			{"extension", "Unknown", core.NewPdfBoolean(true)},
		} {
			t.Run(fmt.Sprintf("indirect=%t/%s", indirect, tc.name), func(t *testing.T) {
				pdf := pageGroupFixture(t, indirect, func(wrap func(core.PdfObject) core.PdfObject) core.PdfObject {
					if tc.key == "" {
						return wrap(tc.value)
					}
					group := core.NewPdfDictionary()
					group.Set("S", wrap(core.NewPdfName("Transparency")))
					group.Set(tc.key, wrap(tc.value))
					return wrap(group)
				})
				if _, err := ReadFlattenableFormWithOptions(t.Context(), pdf, FlattenableOptions{}); !errors.Is(err, ErrInvalidFormPDF) {
					t.Fatalf("got %v, want ErrInvalidFormPDF", err)
				}
			})
		}
	}
}

func TestFlattenablePageGroupCopyBounds(t *testing.T) {
	for _, cycle := range []bool{false, true} {
		t.Run(fmt.Sprintf("cycle=%t", cycle), func(t *testing.T) {
			pdf := pageGroupFixture(t, true, func(wrap func(core.PdfObject) core.PdfObject) core.PdfObject {
				group := core.NewPdfDictionary()
				ref := wrap(group)
				group.Set("S", core.NewPdfName("Transparency"))
				if cycle {
					group.Set("CS", ref)
				} else {
					var value core.PdfObject = core.NewPdfName("DeviceRGB")
					for range 50 {
						value = wrap(core.NewPdfArray(value))
					}
					group.Set("CS", value)
				}
				return ref
			})
			if _, err := ReadFlattenableFormWithOptions(t.Context(), pdf, FlattenableOptions{}); !errors.Is(err, ErrInvalidFormPDF) {
				t.Fatalf("got %v, want ErrInvalidFormPDF", err)
			}
		})
	}
}

func pageGroupFixture(t *testing.T, indirect bool, group func(func(core.PdfObject) core.PdfObject) core.PdfObject) []byte {
	t.Helper()
	var page *core.PdfDictionary
	return attributeFixture(t, indirect, "/Helv 11 Tf", func(_ *core.PdfDictionary, wrap func(core.PdfObject) core.PdfObject) {
		page.Set("Group", group(wrap))
	}, func(p *core.PdfDictionary) {
		page = p
	})
}
