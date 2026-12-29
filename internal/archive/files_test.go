package archive

import (
	"strings"
	"testing"

	"github.com/jtprogru/afterlink/internal/source"
)

const testID source.ArticleID = "a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52"

func TestImmutableInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		id                 source.ArticleID
		kind, origin, data string
	}{
		{"..", "html", "auto", "x"}, {testID, "../html", "auto", "x"}, {testID, "html", "", "x"},
		{testID, "md", "manual", "x"}, {testID, "html", "manual", "\xff"}, {testID, "md", "", " "},
		{testID, "md", "", ""}, {testID, "img", "", "<svg/>"}, {testID, "html", "auto", strings.Repeat("x", 8<<20+1)},
	} {
		if _, err := Describe(tc.id, tc.kind, tc.origin, []byte(tc.data)); err == nil {
			t.Fatal("принят неверный файл", tc.kind)
		}
	}
}
