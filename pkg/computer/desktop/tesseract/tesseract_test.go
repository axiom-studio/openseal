package tesseract

import (
	"bytes"
	"image"
	"testing"
)

// Words of one line join into a line whose box covers them, in the
// picture's pixels; what Tesseract makes of an icon is dropped.
func TestParseTSVJoinsWordsIntoLines(t *testing.T) {
	tsv := bytes.NewBufferString("level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext\n" +
		"1\t1\t0\t0\t0\t0\t0\t0\t800\t600\t-1\t\n" +
		"4\t1\t1\t1\t1\t0\t20\t40\t200\t24\t-1\t\n" +
		"5\t1\t1\t1\t1\t1\t20\t40\t80\t24\t96.5\tRanjan:\n" +
		"5\t1\t1\t1\t1\t2\t110\t42\t110\t22\t91\tprod's down\n" +
		"5\t1\t1\t1\t2\t1\t20\t80\t60\t20\t88\tToday\n" +
		"5\t1\t2\t1\t1\t1\t700\t10\t16\t16\t12\t@&\n")
	lines, err := parseTSV(tsv, image.Pt(0, 0), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 {
		t.Fatalf("lines = %+v", lines)
	}
	if lines[0].Text != "Ranjan: prod's down" || lines[0].Bounds != image.Rect(10, 20, 110, 32) {
		t.Fatalf("first line = %+v", lines[0])
	}
	if lines[1].Text != "Today" || lines[1].Bounds != image.Rect(10, 40, 40, 50) {
		t.Fatalf("second line = %+v", lines[1])
	}
}
