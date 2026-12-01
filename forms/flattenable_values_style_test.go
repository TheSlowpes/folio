// Copyright 2026 Carlos Munoz and the Folio Authors
// SPDX-License-Identifier: Apache-2.0

package forms

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/carlos7ags/folio/core"
	"github.com/carlos7ags/folio/font"
)

func TestFlattenableNullValuesInherit(t *testing.T) {
	for _, indirect := range []bool{false, true} {
		t.Run(fmt.Sprint(indirect), func(t *testing.T) {
			data := attributeFixture(t, indirect, "/Helv 11 Tf",
				func(w *core.PdfDictionary, wrap func(core.PdfObject) core.PdfObject) {
					w.Set("V", wrap(core.NewPdfNull()))
					w.Set("DV", wrap(core.NewPdfNull()))
				})
			form, err := ReadFlattenableForm(t.Context(), data)
			if err != nil {
				t.Fatal(err)
			}
			fields := form.Fields()
			if fields[0].Value != "Prépared by García" || fields[1].Value != "Parent default" {
				t.Fatalf("null overrode inherited values: %+v", fields)
			}
			for _, field := range fields {
				if !field.HasDefaultValue || field.DefaultValue != "Parent default" {
					t.Fatalf("null overrode inherited default: %+v", field)
				}
			}
			pdf, err := form.Flatten(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			assertVisibleAnswers(t, pdf, fields[0].Value, fields[1].Value)
		})
	}
}

func TestFlattenableEmptyValuesOverride(t *testing.T) {
	for _, indirect := range []bool{false, true} {
		t.Run(fmt.Sprint(indirect), func(t *testing.T) {
			data := attributeFixture(t, indirect, "/Helv 11 Tf",
				func(w *core.PdfDictionary, wrap func(core.PdfObject) core.PdfObject) {
					w.Set("V", wrap(core.NewPdfLiteralString("")))
					w.Set("DV", wrap(core.NewPdfLiteralString("")))
				})
			form, err := ReadFlattenableForm(t.Context(), data)
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range form.Fields() {
				if field.Value != "" || field.DefaultValue != "" || !field.HasDefaultValue {
					t.Fatalf("explicit empty value did not override: %+v", field)
				}
			}
			pdf, err := form.Flatten(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			spans, err := assertVisibleAnswers(t, pdf).TextSpans()
			if err != nil {
				t.Fatal(err)
			}
			if len(spans) != 0 {
				t.Fatalf("empty overrides painted inherited text: %+v", spans)
			}
		})
	}
}

func TestFlattenableRejectsStreamTextValues(t *testing.T) {
	for _, key := range []string{"V", "DV"} {
		for _, compressed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/compressed=%v", key, compressed), func(t *testing.T) {
				data := attributeFixture(t, true, "/Helv 11 Tf",
					func(w *core.PdfDictionary, wrap func(core.PdfObject) core.PdfObject) {
						stream := core.NewPdfStream([]byte("Policy A"))
						if compressed {
							stream = core.NewPdfStreamCompressed([]byte("Policy A"))
						}
						w.Set(key, wrap(stream))
					})
				form, err := ReadFlattenableForm(t.Context(), data)
				var fieldErr *FieldValueError
				if form != nil || !errors.Is(err, ErrUnsupportedField) ||
					!errors.As(err, &fieldErr) || fieldErr.ID != "group.with_current.current" ||
					!strings.Contains(err.Error(), "stream values are unsupported") {
					t.Fatalf("stream %s should be rejected explicitly, got %v, %v", key, form, err)
				}
			})
		}
	}
}

func TestFlattenableStandardTextFonts(t *testing.T) {
	for _, face := range font.StandardFonts() {
		t.Run(face.Name(), func(t *testing.T) {
			form, err := ReadFlattenableForm(t.Context(),
				attributeFixture(t, false, "/"+face.Name()+" 11 Tf",
					func(w *core.PdfDictionary, _ func(core.PdfObject) core.PdfObject) {
						w.Remove("MaxLen")
					}))
			if face.Name() == "Symbol" || face.Name() == "ZapfDingbats" {
				if form != nil || !errors.Is(err, ErrUnsupportedStyle) {
					t.Fatalf("symbolic font accepted in WinAnsi path: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			pdf, err := form.Flatten(t.Context(), map[string]string{form.Fields()[0].ID: "Policy A"})
			if err != nil {
				t.Fatal(err)
			}
			assertVisibleAnswers(t, pdf, "Policy A", "Child default")
			assertFieldFailure(t, form, form.Fields()[0].ID, strings.Repeat("W", 100), ErrFieldValueDoesNotFit)
		})
	}
}

func TestFlattenableWidgetColorComponents(t *testing.T) {
	for _, indirect := range []bool{false, true} {
		for _, color := range [][]float64{{0}, {0, 0.5, 1}, {0, 0.5, 1, 0}} {
			t.Run(fmt.Sprintf("%v/%v", indirect, color), func(t *testing.T) {
				data := attributeFixture(t, indirect, "/Helv 11 Tf",
					func(w *core.PdfDictionary, wrap func(core.PdfObject) core.PdfObject) {
						arr := core.NewPdfArray()
						for _, n := range color {
							arr.Add(wrap(core.NewPdfReal(n)))
						}
						mk := core.NewPdfDictionary()
						mk.Set("BG", wrap(arr))
						mk.Set("BC", wrap(arr))
						w.Set("MK", wrap(mk))
					})
				form, err := ReadFlattenableForm(t.Context(), data)
				if err != nil {
					t.Fatal(err)
				}
				w := form.pages[0].widgets[0]
				if !slices.Equal(w.background, color) || !slices.Equal(w.border, color) {
					t.Fatalf("colors lost: background=%v border=%v want=%v", w.background, w.border, color)
				}
				appearances, err := form.appearances(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				fill, stroke := map[int]string{1: " g\n", 3: " rg\n", 4: " k\n"}[len(color)],
					map[int]string{1: " G\n", 3: " RG\n", 4: " K\n"}[len(color)]
				if !bytes.Contains(appearances[0].content, []byte(fill)) || !bytes.Contains(appearances[0].content, []byte(stroke)) {
					t.Fatalf("missing color operators: %s", appearances[0].content)
				}
				pdf, err := form.Flatten(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				assertVisibleAnswers(t, pdf, form.Fields()[0].Value, form.Fields()[1].Value)
			})
		}
	}
}

func TestFlattenableRejectsInvalidWidgetColors(t *testing.T) {
	for _, key := range []string{"BG", "BC"} {
		for _, indirect := range []bool{false, true} {
			for _, tc := range []struct {
				name string
				obj  core.PdfObject
			}{
				{"not array", core.NewPdfInteger(0)},
				{"wrong length", core.NewPdfArray(core.NewPdfInteger(0), core.NewPdfInteger(1))},
				{"not numeric", core.NewPdfArray(core.NewPdfLiteralString("black"))},
				{"below zero", core.NewPdfArray(core.NewPdfReal(-0.1))},
				{"above one", core.NewPdfArray(core.NewPdfReal(1.1))},
			} {
				t.Run(fmt.Sprintf("%s/%v/%s", key, indirect, tc.name), func(t *testing.T) {
					data := attributeFixture(t, indirect, "/Helv 11 Tf",
						func(w *core.PdfDictionary, wrap func(core.PdfObject) core.PdfObject) {
							obj := tc.obj
							if arr, ok := obj.(*core.PdfArray); ok {
								copy := core.NewPdfArray()
								for _, component := range arr.All() {
									copy.Add(wrap(component))
								}
								obj = copy
							}
							mk := core.NewPdfDictionary()
							mk.Set(key, wrap(obj))
							w.Set("MK", wrap(mk))
						})
					if form, err := ReadFlattenableForm(t.Context(), data); form != nil || !errors.Is(err, ErrUnsupportedStyle) {
						t.Fatalf("invalid color accepted: %v", err)
					}
				})
			}
		}
	}
}

func TestFlattenableNoWidgetColor(t *testing.T) {
	for _, indirect := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			obj  core.PdfObject
		}{
			{"absent", nil},
			{"null", core.NewPdfNull()},
			{"empty", core.NewPdfArray()},
		} {
			t.Run(fmt.Sprintf("%v/%s", indirect, tc.name), func(t *testing.T) {
				data := attributeFixture(t, indirect, "/Helv 11 Tf",
					func(w *core.PdfDictionary, wrap func(core.PdfObject) core.PdfObject) {
						mk := core.NewPdfDictionary()
						if tc.obj != nil {
							mk.Set("BG", wrap(tc.obj))
							mk.Set("BC", wrap(tc.obj))
						}
						w.Set("MK", wrap(mk))
					})
				form, err := ReadFlattenableForm(t.Context(), data)
				if err != nil {
					t.Fatal(err)
				}
				w := form.pages[0].widgets[0]
				if len(w.background) != 0 || len(w.border) != 0 {
					t.Fatalf("unexpected color: background=%v border=%v", w.background, w.border)
				}
				if _, err := form.Flatten(t.Context(), nil); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
