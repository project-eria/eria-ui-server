package main

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeTheme(t *testing.T, dir, name string, files map[string]string, signed bool) {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for path, content := range files {
		w.WriteHeader(&tar.Header{Name: path, Mode: 0o644, Size: int64(len(content))})
		w.Write([]byte(content))
	}
	w.Close()
	os.WriteFile(filepath.Join(dir, name+".tar"), buf.Bytes(), 0o644)
	if signed {
		os.WriteFile(filepath.Join(dir, name+".tar.sig"), []byte("c2lnbmF0dXJl\n"), 0o644)
	}
}

func TestThemes(t *testing.T) {
	dir := t.TempDir()
	writeTheme(t, dir, "minimal", map[string]string{
		"theme.json": `{"id":"minimal","name":"Minimal","version":"0.1.0","aspects":[{"id":"clair","name":"Clair"}],
			"pages":[{"tag":"minimal-page"},{"tag":"minimal-wall","layout":"main"},{"tag":"minimal-phone","layout":"main"}]}`,
		"index.js": "export {};",
	}, true)
	writeTheme(t, dir, "nosig", map[string]string{"theme.json": `{"id":"nosig"}`}, false)
	writeTheme(t, dir, "renamed", map[string]string{"theme.json": `{"id":"other"}`}, true)

	byID := map[string]Theme{}
	for _, th := range Themes(dir) {
		byID[th.ID] = th
	}
	if m := byID["minimal"]; m.Error != "" || m.Name != "Minimal" || len(m.Aspects) != 1 || m.Hash == "" || m.Report ||
		!slices.Equal(m.Layouts, []string{"minimal-page", "main"}) {
		t.Errorf("minimal = %+v", m)
	}
	if byID["nosig"].Error == "" || byID["renamed"].Error == "" {
		t.Errorf("unsigned or renamed theme accepted: %+v %+v", byID["nosig"], byID["renamed"])
	}
	if themeHash(dir, "minimal") != byID["minimal"].Hash || themeHash(dir, "nosig") != "" || themeHash(dir, "") != "" {
		t.Error("themeHash gives a wrong answer")
	}
	a, err := themeArchive(dir, "minimal")
	if err != nil || a["signature"] != "c2lnbmF0dXJl" {
		t.Fatalf("archive = %v, %v", a, err)
	}
	if raw, _ := base64.StdEncoding.DecodeString(a["archive"]); len(raw) == 0 {
		t.Error("empty archive")
	}
	if _, err := themeArchive(dir, "../minimal"); err == nil {
		t.Error("path outside the themes folder accepted")
	}
}

// A theme published on the coordinator is placed beside the hand-dropped
// ones, checked against its sha256, and fetched only when it changed.
func TestPlaceThemes(t *testing.T) {
	archive := []byte("tar")
	var fetches int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches++
		w.Write(archive)
	}))
	defer srv.Close()
	dir := t.TempDir()
	hex := publishedTheme{ID: "hex", Version: "0.17.0", URL: srv.URL, Sha256: sha256Hex(archive), Signature: "c2ln"}

	if !placeThemes(dir, []publishedTheme{hex}) {
		t.Fatal("not placed")
	}
	if sig, _ := os.ReadFile(filepath.Join(dir, "hex.tar.sig")); string(sig) != "c2ln\n" {
		t.Fatalf("signature %q", sig)
	}
	if placeThemes(dir, []publishedTheme{hex}) || fetches != 1 {
		t.Fatal("an unchanged theme is fetched again")
	}
	bad := hex
	bad.Version, bad.Sha256 = "0.18.0", sha256Hex([]byte("other"))
	if placeThemes(dir, []publishedTheme{bad, {ID: "../x", URL: srv.URL}}) {
		t.Fatal("an archive that differs from its sha256, or a bad id, was placed")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "hex.tar")); string(got) != "tar" {
		t.Fatal("the placed theme was touched")
	}
}
