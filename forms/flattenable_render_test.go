// Copyright 2026 Carlos Munoz and the Folio Authors
// SPDX-License-Identifier: Apache-2.0

package forms

import (
	"bytes"
	"slices"
	"testing"

	"github.com/carlos7ags/folio/document"
	"github.com/carlos7ags/folio/font"
	"github.com/carlos7ags/folio/reader"
)

func TestFlattenableFormPaintsEditedValues(t *testing.T) {
	doc := document.NewDocument(document.PageSizeLetter)
	page := doc.AddPage()
	page.AddText("Original background", font.Helvetica, 12, 50, 730)
	form := NewAcroForm().
		Add(NewTextField("name", [4]float64{50, 650, 290, 680}, 0).SetValue("Original answer")).
		Add(NewCheckbox("checked", [4]float64{50, 600, 75, 625}, 0, true)).
		Add(NewCheckbox("unchecked", [4]float64{50, 550, 75, 575}, 0, false))
	doc.SetAcroForm(form)
	var input bytes.Buffer
	if _, err := doc.WriteTo(&input); err != nil {
		t.Fatal(err)
	}
	opened, err := ReadFlattenableForm(t.Context(), input.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	fields := opened.Fields()
	if fields[1].Value != "yes" || fields[2].Value != "no" {
		t.Fatalf("checkbox defaults = %q, %q", fields[1].Value, fields[2].Value)
	}
	pdf, err := opened.Flatten(t.Context(), map[string]string{
		"name": "Edited answer", "checked": "no", "unchecked": "yes",
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := reader.Parse(pdf)
	if err != nil {
		t.Fatal(err)
	}
	output, err := result.Page(0)
	if err != nil {
		t.Fatal(err)
	}
	if result.Catalog().Get("AcroForm") != nil || output.Dict().Get("Annots") != nil {
		t.Fatal("result still carries interactive form fields")
	}
	spans, err := output.TextSpans()
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []struct {
		text string
		y    float64
	}{{"Original background", 730}, {"Edited answer", 661}} {
		if !slices.ContainsFunc(spans, func(span reader.TextSpan) bool {
			return span.Visible && span.Text == expected.text && span.Y >= expected.y-1 && span.Y <= expected.y+1
		}) {
			t.Errorf("expected visible %q near y=%v; got %+v", expected.text, expected.y, spans)
		}
	}
	if slices.ContainsFunc(spans, func(span reader.TextSpan) bool { return span.Text == "Original answer" }) {
		t.Error("original answer was painted instead of the edited one")
	}
	paths, err := output.PathOps()
	if err != nil {
		t.Fatal(err)
	}
	hasMark := func(bottom float64) bool {
		return slices.ContainsFunc(paths, func(path reader.PathOp) bool {
			return path.Type == reader.PathLine && path.Painted == reader.PaintStroke &&
				len(path.Points) > 0 && path.Points[0][0] >= 50 && path.Points[0][0] <= 75 &&
				path.Points[0][1] >= bottom && path.Points[0][1] <= bottom+25
		})
	}
	if hasMark(600) || !hasMark(550) {
		t.Error("only the second checkbox should have a painted mark")
	}
}

func TestWrapLinesConsumesSoftBreakSpaces(t *testing.T) {
	widths := font.StandardFontByteWidths(font.Courier.Name())
	for _, tc := range []struct {
		name, input string
		want        []string
	}{
		{"space beyond a full line", "abc def", []string{"abc", "def"}},
		{"run of spaces", "ab  cd", []string{"ab", "cd"}},
		{"explicit blank lines", "abc \n\ndef\n", []string{"abc", "", "def", ""}},
		{"unbroken word", "abcdef", []string{"abc", "def"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Three Courier glyphs at 10pt occupy 18 points.
			if got := wrapLines(
				tc.input,
				18,
				10,
				widths,
			); !slices.Equal(got, tc.want) {
				t.Fatalf(
					"wrapLines(%q) = %q, want %q",
					tc.input,
					got,
					tc.want,
				)
			}
		})
	}
}
