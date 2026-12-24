package web

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// app/api.js recognizes server errors by their English text, so rewording
// one in Go would quietly drop its translation. Every message it lists must
// still be in the server's source, and every key it uses in all four
// languages.
func TestServerErrorsAreTranslated(t *testing.T) {
	api, err := FS.ReadFile("app/api.js")
	if err != nil {
		t.Fatal(err)
	}
	i18n, err := FS.ReadFile("i18n.js")
	if err != nil {
		t.Fatal(err)
	}

	var server strings.Builder
	err = filepath.WalkDir("../internal", func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		server.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	pairs := regexp.MustCompile(`(?m)^  \["([^"]+)", "([^"]+)"\],$`).FindAllStringSubmatch(string(api), -1)
	if len(pairs) == 0 {
		t.Fatal("found no messages in app/api.js; has ERROR_KEYS_BY_MESSAGE changed shape?")
	}
	keys := map[string]bool{}
	for _, p := range pairs {
		if !strings.Contains(server.String(), `"`+p[1]) {
			t.Errorf("no server error starts with %q any more", p[1])
		}
		keys[p[2]] = true
	}
	for _, m := range regexp.MustCompile(`"(errors\.\w+)"`).FindAllStringSubmatch(string(api), -1) {
		keys[m[1]] = true
	}
	for key := range keys {
		if n := strings.Count(string(i18n), `"`+key+`":`); n != 4 {
			t.Errorf("%s is in %d of the 4 languages in i18n.js", key, n)
		}
	}
}
