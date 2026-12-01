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
	"github.com/carlos7ags/folio/document"
	"github.com/carlos7ags/folio/reader"
)

func assertVisibleAnswers(t *testing.T, pdf []byte, answers ...string) *reader.PageInfo {
	t.Helper()
	r, err := reader.ParseWithOptions(pdf, reader.ReadOptions{Strictness: reader.StrictnessStrict})
	if err != nil {
		t.Fatal(err)
	}
	page, err := r.Page(0)
	if err != nil {
		t.Fatal(err)
	}
	spans, err := page.TextSpans()
	if err != nil {
		t.Fatal(err)
	}
	for _, answer := range answers {
		if !slices.ContainsFunc(spans, func(span reader.TextSpan) bool {
			return span.Visible && span.Text == answer
		}) {
			t.Errorf("missing visible answer %q: %+v", answer, spans)
		}
	}
	return page
}

func TestFlattenableInheritedDefaults(t *testing.T) {
	for _, indirect := range []bool{false, true} {
		t.Run(fmt.Sprint(indirect), func(t *testing.T) {
			data := attributeFixture(t, indirect, "/Helv 11 Tf",
				func(w *core.PdfDictionary, _ func(core.PdfObject) core.PdfObject) {
					w.Remove("DV")
				})
			form, err := ReadFlattenableForm(t.Context(), data)
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range form.Fields() {
				if !field.HasDefaultValue || field.DefaultValue != "Parent default" {
					t.Fatalf("inherited default lost: %+v", field)
				}
			}
			if form.Fields()[1].Value != "Parent default" {
				t.Fatal("missing current value must fall back to inherited default")
			}
			pdf, err := form.Flatten(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			assertVisibleAnswers(t, pdf, "Prépared by García", "Parent default")
		})
	}
}

func TestFlattenableDefaultPresence(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprint(explicit), func(t *testing.T) {
			attrs := fieldAttrs{kind: "Tx", value: core.NewPdfLiteralString("Current")}
			if explicit {
				attrs.defaultValue = core.NewPdfLiteralString("")
			}
			got, err := attrs.field("answer", "Answer", DefaultMaxAnswerRunes)
			if err != nil {
				t.Fatal(err)
			}
			if got.Value != "Current" || got.DefaultValue != "" || got.HasDefaultValue != explicit {
				t.Fatalf("default presence: %+v", got)
			}
		})
	}
}

func TestFlattenableCallerLimits(t *testing.T) {
	data := attributeFixture(t, false, "/Helv 11 Tf", nil)
	if _, err := ReadFlattenableFormWithOptions(t.Context(), data, FlattenableOptions{MaxFields: 1}); !errors.Is(err, ErrTooManyFields) {
		t.Fatalf("field limit: %v", err)
	}
	for _, options := range []FlattenableOptions{
		{MaxFields: -1}, {MaxAnswerRunes: -1},
		{MaxFields: int(^uint(0) >> 1)}, {MaxAnswerRunes: int(^uint(0) >> 1)},
	} {
		if _, err := ReadFlattenableFormWithOptions(t.Context(), data, options); !errors.Is(err, ErrInvalidFlattenableOptions) {
			t.Fatalf("invalid options %+v: %v", options, err)
		}
	}
	// A low answer limit also applies to effective starting values, with a
	// field-specific error rather than silently shortening the template.
	if _, err := ReadFlattenableFormWithOptions(t.Context(), data, FlattenableOptions{MaxAnswerRunes: 5}); !errors.Is(err, ErrFieldValueTooLong) || !errors.Is(err, ErrUnsupportedStyle) {
		t.Fatalf("starting answer limit: %v", err)
	}
	doc := document.NewDocument(document.PageSizeLetter)
	doc.AddPage()
	fields := NewAcroForm()
	for i := range DefaultMaxFields + 1 {
		fields.Add(NewTextField(fmt.Sprintf("field%d", i), [4]float64{20, 20, 200, 50}, 0))
	}
	doc.SetAcroForm(fields)
	var input bytes.Buffer
	if _, err := doc.WriteTo(&input); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFlattenableForm(t.Context(), input.Bytes()); !errors.Is(err, ErrTooManyFields) {
		t.Fatalf("default field limit: %v", err)
	}
	raised, err := ReadFlattenableFormWithOptions(t.Context(), input.Bytes(), FlattenableOptions{MaxFields: DefaultMaxFields + 1})
	if err != nil || len(raised.Fields()) != DefaultMaxFields+1 {
		t.Fatalf("raised field limit: %v", err)
	}
}

func TestFlattenableAnswerLimitsAndFit(t *testing.T) {
	data := attributeFixture(t, true, "/Helv 11 Tf", nil)
	form, err := ReadFlattenableFormWithOptions(t.Context(), data, FlattenableOptions{MaxAnswerRunes: 20})
	if err != nil {
		t.Fatal(err)
	}
	id := form.Fields()[0].ID
	// WinAnsi accented characters count once each, not by UTF-8 byte length.
	answer := strings.Repeat("é", 20)
	pdf, err := form.Flatten(t.Context(), map[string]string{id: answer})
	if err != nil {
		t.Fatal(err)
	}
	assertVisibleAnswers(t, pdf, answer)
	for _, answer := range []string{strings.Repeat("é", 21), strings.Repeat("x", 81)} {
		assertFieldFailure(t, form, id, answer, ErrFieldValueTooLong)
	}
	if form.Fields()[0].Value != "Prépared by García" {
		t.Fatal("failed flatten mutated the starting value")
	}
	// Raising the caller limit must not override the source /MaxLen.
	raised, err := ReadFlattenableFormWithOptions(t.Context(), data, FlattenableOptions{MaxAnswerRunes: 100})
	if err != nil {
		t.Fatal(err)
	}
	if raised.Fields()[0].MaxLength != 42 {
		t.Fatal("source MaxLen lost")
	}
	assertFieldFailure(t, raised, id, strings.Repeat("x", 43), ErrFieldValueTooLong)
	assertFieldFailure(t, raised, id, strings.Repeat("W", 42), ErrFieldValueDoesNotFit)
}

func TestFlattenableRaisedAnswerLimit(t *testing.T) {
	doc := document.NewDocument(document.PageSizeLetter)
	doc.AddPage()
	field := NewMultilineTextField("answer", [4]float64{20, 20, 590, 750}, 0)
	field.FontSize = 6
	doc.SetAcroForm(NewAcroForm().Add(field))
	var input bytes.Buffer
	if _, err := doc.WriteTo(&input); err != nil {
		t.Fatal(err)
	}
	answer := strings.Repeat("a", DefaultMaxAnswerRunes+1)
	form, err := ReadFlattenableForm(t.Context(), input.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	assertFieldFailure(t, form, "answer", answer, ErrFieldValueTooLong)
	form, err = ReadFlattenableFormWithOptions(t.Context(), input.Bytes(), FlattenableOptions{MaxAnswerRunes: len(answer)})
	if err != nil {
		t.Fatal(err)
	}
	pdf, err := form.Flatten(t.Context(), map[string]string{"answer": answer})
	if err != nil {
		t.Fatal(err)
	}
	page := assertVisibleAnswers(t, pdf)
	spans, err := page.TextSpans()
	if err != nil {
		t.Fatal(err)
	}
	var painted strings.Builder
	for _, span := range spans {
		if span.Visible {
			painted.WriteString(span.Text)
		}
	}
	if painted.String() != answer {
		t.Fatalf("raised limit clipped the answer: painted %d of %d bytes", painted.Len(), len(answer))
	}
}

func assertFieldFailure(t *testing.T, form *FlattenableForm, id, answer string, want error) {
	t.Helper()
	pdf, err := form.Flatten(t.Context(), map[string]string{id: answer})
	var fieldError *FieldValueError
	if pdf != nil || !errors.Is(err, want) || !errors.As(err, &fieldError) || fieldError.ID != id {
		t.Fatalf("want %v for %s with no PDF, got %d bytes, %v", want, id, len(pdf), err)
	}
}

func TestFlattenablePreservesPageBoxes(t *testing.T) {
	media := reader.Box{X1: 10, Y1: 20, X2: 510, Y2: 520}
	crop := reader.Box{X1: 20, Y1: 30, X2: 490, Y2: 490}
	data := attributeFixture(t, true, "/Helv 11 Tf", nil, func(page *core.PdfDictionary) {
		for name, box := range map[string]reader.Box{"MediaBox": media, "CropBox": crop} {
			page.Set(name, core.NewPdfArray(core.NewPdfReal(box.X1), core.NewPdfReal(box.Y1), core.NewPdfReal(box.X2), core.NewPdfReal(box.Y2)))
		}
	})
	form, err := ReadFlattenableForm(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	pdf, err := form.Flatten(t.Context(), map[string]string{form.Fields()[0].ID: "At original coordinates"})
	if err != nil {
		t.Fatal(err)
	}
	page := assertVisibleAnswers(t, pdf, "At original coordinates", "Child default")
	if page.MediaBox != media || page.CropBox != crop {
		t.Fatalf("page boxes changed: media=%+v, crop=%+v", page.MediaBox, page.CropBox)
	}
	spans, err := page.TextSpans()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(spans, func(span reader.TextSpan) bool {
		return span.Visible && span.Text == "At original coordinates" && span.X >= 30 && span.X < 400 && span.Y >= 420 && span.Y <= 450
	}) {
		t.Fatalf("answer moved from source widget rectangle: %+v", spans)
	}
}
