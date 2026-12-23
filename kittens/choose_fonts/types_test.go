package choose_fonts

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestFontSpecFeatures(t *testing.T) {
	fs, err := NewFontSpec("family='Fira Code' features=' +zero  +ss01\t-liga '", nil)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(`family='Fira Code' features='+zero +ss01 -liga'`, fs.String()); diff != "" {
		t.Fatalf("Incorrect font spec:\n%s", diff)
	}
}
