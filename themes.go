package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	zlog "github.com/rs/zerolog/log"
)

// Themes (eria-ui-app PLAN §5.00): one signed archive per theme, dropped in
// the themes folder as <id>.tar and <id>.tar.sig. The server only serves
// them; the app checks the signature before loading anything.

type Theme struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Version string        `json:"version"` // from theme.json
	Hash    string        `json:"hash"`    // of the archive: the app re-downloads when it changes
	Aspects []ThemeAspect `json:"aspects"`
	Layouts []string      `json:"layouts"` // offered when a page is created (theme.json pages: layout, else tag)
	Report  bool          `json:"report"`  // ships a REPORT.md (else "unverified")
	Error   string        `json:"error,omitempty"`
}

type ThemeAspect struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// maxTheme bounds an archive (fonts and icons included).
const maxTheme = 16 << 20

var themeID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Themes lists the archives of dir; an unreadable one is listed with its error.
func Themes(dir string) []Theme {
	list := []Theme{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".tar")
		if !ok || !themeID.MatchString(id) {
			continue
		}
		t, err := readTheme(dir, id)
		if err != nil {
			t = Theme{ID: id, Error: err.Error()}
		}
		list = append(list, t)
	}
	return list
}

func readTheme(dir, id string) (Theme, error) {
	archive, err := os.ReadFile(filepath.Join(dir, id+".tar"))
	if err != nil {
		return Theme{}, err
	}
	if len(archive) > maxTheme {
		return Theme{}, errors.New("archive too large")
	}
	if _, err := os.Stat(filepath.Join(dir, id+".tar.sig")); err != nil {
		return Theme{}, errors.New("no signature (" + id + ".tar.sig)")
	}
	var manifest struct {
		ID, Name, Version string
		Aspects           []ThemeAspect
		Pages             []struct{ Tag, Layout string }
	}
	report := false
	r := tar.NewReader(bytes.NewReader(archive))
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Theme{}, err
		}
		switch strings.TrimPrefix(h.Name, "./") {
		case "theme.json":
			if err := json.NewDecoder(r).Decode(&manifest); err != nil {
				return Theme{}, errors.New("theme.json: " + err.Error())
			}
		case "REPORT.md":
			report = true
		}
	}
	if manifest.ID != id {
		return Theme{}, errors.New("theme.json id differs from the archive name")
	}
	layouts := []string{}
	for _, p := range manifest.Pages {
		l := p.Layout
		if l == "" {
			l = p.Tag
		}
		if l != "" && !slices.Contains(layouts, l) {
			layouts = append(layouts, l)
		}
	}
	sum := sha256.Sum256(archive)
	return Theme{ID: id, Name: manifest.Name, Version: manifest.Version, Hash: hex.EncodeToString(sum[:8]),
		Aspects: manifest.Aspects, Layouts: layouts, Report: report}, nil
}

// themeArchive returns a theme's archive and signature, for the app to check.
func themeArchive(dir, id string) (map[string]string, error) {
	if !themeID.MatchString(id) {
		return nil, errNoTheme
	}
	archive, err := os.ReadFile(filepath.Join(dir, id+".tar"))
	if err != nil {
		return nil, errNoTheme
	}
	sig, err := os.ReadFile(filepath.Join(dir, id+".tar.sig"))
	if err != nil {
		return nil, errNoTheme
	}
	return map[string]string{"archive": base64.StdEncoding.EncodeToString(archive), "signature": strings.TrimSpace(string(sig))}, nil
}

// themeHash is the version the resource manifest gives for a theme; "" when
// the theme is Base or missing (the app then shows Base).
func themeHash(dir, id string) string {
	if id == "" {
		return ""
	}
	t, err := readTheme(dir, id)
	if err != nil {
		return ""
	}
	return t.Hash
}

var errNoTheme = errors.New("unknown theme")

// publishedTheme is a theme the admin published on the coordinator
// (its property themes, AUTH-DESIGN §3.6).
type publishedTheme struct {
	ID        string `json:"id"`
	Version   string `json:"version"`
	URL       string `json:"url"` // on the coordinator's artifact server
	Sha256    string `json:"sha256"`
	Signature string `json:"signature"` // minisign: the app checks it
}

// placeThemes puts in dir the published themes it doesn't have yet, each
// archive checked against its sha256; true when one changed. A theme dropped
// by hand stays until a published one takes its id.
func placeThemes(dir string, themes []publishedTheme) bool {
	changed := false
	for _, t := range themes {
		if !themeID.MatchString(t.ID) {
			continue
		}
		path := filepath.Join(dir, t.ID+".tar")
		if sig, err := os.ReadFile(path + ".sig"); err == nil && strings.TrimSpace(string(sig)) == t.Signature {
			if archive, err := os.ReadFile(path); err == nil && sha256Hex(archive) == t.Sha256 {
				continue
			}
		}
		if err := placeTheme(path, t); err != nil {
			zlog.Warn().Err(err).Str("theme", t.ID).Msg("[themes] Can't place the published theme")
			continue
		}
		zlog.Info().Str("theme", t.ID).Str("version", t.Version).Msg("[themes] Published theme placed")
		changed = true
	}
	return changed
}

func placeTheme(path string, t publishedTheme) error {
	resp, err := packageClient.Get(t.URL) // the coordinator's artifact server
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("artifact server answered %d", resp.StatusCode)
	}
	archive, err := io.ReadAll(io.LimitReader(resp.Body, maxTheme+1))
	switch {
	case err != nil:
		return err
	case len(archive) > maxTheme:
		return errors.New("archive too large")
	case sha256Hex(archive) != t.Sha256:
		return errors.New("archive sha256 differs from the published one")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// ponytail: two renames, an app reading between them gets a mismatched pair,
	// refuses it and fetches again at the push that follows.
	for _, f := range []struct {
		path string
		data []byte
	}{{path + ".sig", []byte(t.Signature + "\n")}, {path, archive}} {
		if err := os.WriteFile(f.path+".tmp", f.data, 0o644); err != nil {
			return err
		}
		if err := os.Rename(f.path+".tmp", f.path); err != nil {
			return err
		}
	}
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
