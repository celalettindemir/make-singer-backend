package main

// legacy-names:ignore-file

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

// Legacy-name guard (native 16). testdata/legacy-names.txt is a copy of
// native/tools/legacy-names.txt from the doc repo; the matching rules below
// are a Go port of native/tools/check-legacy-names.mjs, minus its JSON/i18n
// handling (wire.txt and the migrations are not JSON). Keep the file in sync
// when the doc list changes.
//
// Files that hold legacy names on purpose are not scanned: wirecheck skips
// internal/dbrename/, cmd/rename-migrate/ and internal/jobs/legacy.go (see
// skipDirs and skipFiles), so wire.txt never contains their literals, and the
// migrations globbed here live in internal/*/migrations only.

const legacyNamesFile = "testdata/legacy-names.txt"

// uiCopyLines are wire.txt lines that are Turkish user-facing copy (login
// page text, validation messages), which the spec keeps. Exact lines only;
// anything else naming a legacy name is a failure.
var uiCopyLines = map[string]bool{
	"STR\t\" ile giris yap\"": true,
	"STR\t\"Bu giris istegi zaten kullanildi, lutfen uygulamadan tekrar deneyin.\"": true,
	"STR\t\"E-posta veya sifre hatali.\"":                                           true,
	"STR\t\"Oturum dogrulanamadi, lutfen giris sayfasini yeniden acin.\"":           true,
	"STR\t\"Saglayici e-posta adresinizi bize vermedigi icin yeni bir hesap olusturulamadi. Lutfen e-posta ve sifre ile giris yapin ya da diger giris yontemini kullanin.\"": true,
	"STR\t\"sifre en az 10 karakter olmali\"": true,
}

type legacyNames struct{ plain, prefix, contextual []string }

func parseLegacyNames(text string) legacyNames {
	var n legacyNames
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "~"):
			n.contextual = append(n.contextual, line[1:])
		case strings.HasSuffix(line, "*"):
			n.prefix = append(n.prefix, strings.TrimSuffix(line, "*"))
		default:
			n.plain = append(n.plain, line)
		}
	}
	return n
}

func isNameChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

// runes around [i, j) in line (rune slices).
func prevRune(line []rune, i int) (rune, bool) {
	if i == 0 {
		return 0, false
	}
	return line[i-1], true
}

func nextRune(line []rune, j int) (rune, bool) {
	if j >= len(line) {
		return 0, false
	}
	return line[j], true
}

func isSpace(r rune) bool { return unicode.IsSpace(r) }

// contextualAt reports whether the token at [i, j) is used as a name.
func contextualAt(line []rune, i, j int) bool {
	p, hasP := prevRune(line, i)
	n, hasN := nextRune(line, j)
	notNameNext := !hasN || !isNameChar(n)
	// quoted
	if hasP && hasN && strings.ContainsRune("\"'`", p) && strings.ContainsRune("\"'`", n) {
		return true
	}
	// query parameter
	if hasP && (p == '?' || p == '&') && hasN && n == '=' {
		return true
	}
	// route segment, path parameter
	if hasP && (p == '/' || p == '{' || p == ':') && notNameNext {
		return true
	}
	before := string(line[:i])
	after := string(line[j:])
	// yaml key: line start, optional "- ", token, optional spaces, ':' not followed by a word char
	trimmed := strings.TrimLeft(before, " \t")
	if trimmed == "" || strings.TrimLeft(strings.TrimPrefix(trimmed, "-"), " \t") == "" && strings.HasPrefix(trimmed, "-") && len(trimmed) > 1 {
		rest := strings.TrimLeft(after, " \t")
		if strings.HasPrefix(rest, ":") {
			r := []rune(rest[1:])
			if len(r) == 0 || (!unicode.IsLetter(r[0]) && !unicode.IsDigit(r[0]) && r[0] != '_') {
				return true
			}
		}
	}
	// bare list item: "- name" alone on the line
	if strings.HasPrefix(trimmed, "-") && len(trimmed) > 1 && strings.TrimLeft(trimmed[1:], " \t") == "" && strings.TrimSpace(after) == "" {
		return true
	}
	// flow list item inside [...]: preceded by '[' or a separator, followed by ',' or ']'
	rest := strings.TrimLeft(after, " \t")
	if strings.HasPrefix(rest, ",") || strings.HasPrefix(rest, "]") {
		if k := strings.LastIndex(before, "["); k >= 0 && !strings.Contains(before[k:], "]") {
			between := []rune(before[k+1:])
			if len(between) == 0 || between[len(between)-1] == ',' || isSpace(between[len(between)-1]) {
				return true
			}
		}
	}
	// parameter name: "name: token"
	if t := strings.TrimRight(before, " \t"); len(t) < len(before) && strings.HasSuffix(t, "name:") {
		w := strings.TrimSuffix(t, "name:")
		if wr := []rune(w); len(wr) == 0 || !isNameChar(wr[len(wr)-1]) {
			if notNameNext {
				return true
			}
		}
	}
	return false
}

// legacyHits returns the legacy names found in one line.
func legacyHits(line string, n legacyNames) []string {
	rs := []rune(line)
	var hits []string
	find := func(name string, accept func(i, j int) bool) {
		nr := []rune(name)
		for i := 0; i+len(nr) <= len(rs); i++ {
			if string(rs[i:i+len(nr)]) != name {
				continue
			}
			if accept(i, i+len(nr)) {
				hits = append(hits, name)
			}
		}
	}
	for _, name := range n.plain {
		first, last := []rune(name)[0], []rune(name)[len([]rune(name))-1]
		find(name, func(i, j int) bool {
			if p, ok := prevRune(rs, i); ok && isNameChar(first) && isNameChar(p) {
				return false
			}
			if x, ok := nextRune(rs, j); ok && isNameChar(last) && isNameChar(x) {
				return false
			}
			return true
		})
	}
	for _, name := range n.prefix {
		find(name, func(i, _ int) bool {
			p, ok := prevRune(rs, i)
			return !ok || !isNameChar(p)
		})
	}
	for _, name := range n.contextual {
		find(name, func(i, j int) bool { return contextualAt(rs, i, j) })
	}
	return hits
}

func TestLegacyHits(t *testing.T) {
	n := parseLegacyNames("giris\nprofil\n~tur\nbolum*\n")
	cases := []struct {
		line string
		want int
	}{
		{`STR	"/giris"`, 1},
		{`STR	"profile"`, 0},
		{`STR	"new-profil"`, 0},
		{`STR	"profil_yok"`, 0},
		{`STR	"tur"`, 1},
		{`STR	"the tur of"`, 0},
		{`STR	"/api/tur/x"`, 1},
		{`STR	"?tur=1"`, 1},
		{`TAG	json:"tur"`, 1},
		{`tur: x`, 1},
		{`  - tur`, 1},
		{`[a, tur, b]`, 1},
		{`name: tur`, 1},
		{`return 1 turn`, 0},
		{`bolumler ve /bolum`, 2},
		{`x bolum`, 1},
		{`xbolum`, 0},
	}
	for _, c := range cases {
		if got := len(legacyHits(c.line, n)); got != c.want {
			t.Errorf("%q: %d hits, want %d", c.line, got, c.want)
		}
	}
}

// TestWire_NoLegacyNames fails when the wire snapshot or an embedded
// migration still holds a Turkish name that native 16 removed.
func TestWire_NoLegacyNames(t *testing.T) {
	raw, err := os.ReadFile(legacyNamesFile)
	if err != nil {
		t.Fatal(err)
	}
	names := parseLegacyNames(string(raw))
	if len(names.plain)+len(names.prefix)+len(names.contextual) == 0 {
		t.Fatal("no legacy names parsed")
	}
	files := []string{snapshotFile}
	migrations, err := filepath.Glob(filepath.Join("..", "..", "internal", "*", "migrations", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, migrations...)
	if len(files) < 2 {
		t.Fatal("no migrations found")
	}
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(body), "\n") {
			if strings.Contains(line, "legacy-names:ignore") || (f == snapshotFile && uiCopyLines[line]) {
				continue
			}
			for _, h := range legacyHits(line, names) {
				t.Errorf("%s:%d: legacy name %q", f, i+1, h)
			}
		}
	}
}
