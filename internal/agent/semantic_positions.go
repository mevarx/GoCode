package agent

import (
	"errors"
	"sort"
	"unicode/utf8"
)

type semanticPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type semanticRange struct {
	Start semanticPosition `json:"start"`
	End   semanticPosition `json:"end"`
}

type semanticTextEdit struct {
	Range   semanticRange `json:"range"`
	NewText string        `json:"newText"`
}

type semanticDocument struct {
	data  []byte
	lines []int
}

func newSemanticDocument(data []byte) semanticDocument {
	doc := semanticDocument{data: data, lines: []int{0}}
	for i, b := range data {
		if b == '\n' {
			doc.lines = append(doc.lines, i+1)
		}
	}
	return doc
}

// offset converts a zero-based LSP position, or a Unicode scalar column when
// encoding is utf-32, to an offset in the original file bytes.
func (d semanticDocument) offset(position semanticPosition, encoding string) (int, error) {
	if position.Line < 0 || position.Line >= len(d.lines) || position.Character < 0 {
		return 0, errors.New("position is outside the file")
	}
	start, end := d.lines[position.Line], len(d.data)
	if position.Line+1 < len(d.lines) {
		end = d.lines[position.Line+1] - 1
		if end > start && d.data[end-1] == '\r' {
			end--
		}
	}
	var column int
	for i := start; i < end; {
		if column == position.Character {
			return i, nil
		}
		r, width := utf8.DecodeRune(d.data[i:end])
		column += semanticRuneUnits(r, width, encoding)
		i += width
	}
	if column == position.Character {
		return end, nil
	}
	return 0, errors.New("position is outside a character boundary")
}

func semanticRuneUnits(r rune, width int, encoding string) int {
	switch encoding {
	case "utf-8":
		return width
	case "utf-16":
		if r > 0xffff {
			return 2
		}
	}
	return 1
}

func (d semanticDocument) character(line, offset int, encoding string) int {
	if encoding == "utf-8" {
		return offset - d.lines[line]
	}
	column := 0
	for i := d.lines[line]; i < offset; {
		r, width := utf8.DecodeRune(d.data[i:offset])
		column += semanticRuneUnits(r, width, encoding)
		i += width
	}
	return column
}

func (d semanticDocument) apply(edits []semanticTextEdit, encoding string) ([]byte, error) {
	type span struct {
		start, end int
		text       string
	}
	spans := make([]span, 0, len(edits))
	for _, edit := range edits {
		start, err := d.offset(edit.Range.Start, encoding)
		if err != nil {
			return nil, err
		}
		end, err := d.offset(edit.Range.End, encoding)
		if err != nil {
			return nil, err
		}
		if end < start {
			return nil, errors.New("language server returned an inverted edit")
		}
		spans = append(spans, span{start, end, edit.NewText})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	out := make([]byte, 0, len(d.data))
	cursor, lastStart := 0, -1
	for _, edit := range spans {
		if edit.start < cursor || edit.start == lastStart {
			return nil, errors.New("language server returned overlapping edits")
		}
		out = append(out, d.data[cursor:edit.start]...)
		out = append(out, edit.text...)
		cursor, lastStart = edit.end, edit.start
	}
	return append(out, d.data[cursor:]...), nil
}
