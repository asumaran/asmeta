package main

// The language of a descriptor, per owner of the workspace's repo: the
// language map (~/.config/asmeta/languages), one line `<owner> <language>`,
// `default` for unlisted owners. A file and not only a variable, because
// herdr runs the plugin with the server's environment: a new variable needs
// a server restart, a file is read on every run.

import (
	"os"
	"path/filepath"
	"strings"
)

// aiEnglishName is the default language of the descriptors.
const aiEnglishName = "English"

// langMapPath is $ASMETA_LANG_MAP (tests, overrides), else the installed map.
// An empty or blank variable counts as unset.
func langMapPath() string {
	if p := strings.TrimSpace(os.Getenv("ASMETA_LANG_MAP")); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "asmeta", "languages")
}

// loadLangMap reads the map. A missing file is silent (nil map, no default);
// one that exists but cannot be read is logged.
func loadLangMap() (owners map[string]string, def string) {
	path := langMapPath()
	if path == "" {
		return nil, ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			logf("language map unreadable: %v", err)
		}
		return nil, ""
	}
	return parseLangMap(string(data))
}

// parseLangMap parses `<owner> <language>` lines: blank lines and #-comments
// ignored, CRLF tolerated, owners lowercased, first match wins. The language
// is the rest of the line ("Brazilian Portuguese"); a line with no language
// is ignored with a warning, never an error.
func parseLangMap(data string) (owners map[string]string, def string) {
	owners = map[string]string{}
	defSet := false
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			logf("language map: ignoring malformed line %q", line)
			continue
		}
		owner, lang := strings.ToLower(fields[0]), strings.Join(fields[1:], " ")
		if owner == "default" {
			if !defSet {
				def, defSet = lang, true
			}
			continue
		}
		if _, ok := owners[owner]; !ok {
			owners[owner] = lang
		}
	}
	return owners, def
}

// repoOwner is the GitHub owner of the repo w's work belongs to, in lower
// case: the one its PRs are opened in (the upstream of a fork, else the
// origin). "" when the checkout has no GitHub remote.
func repoOwner(w *workspace) string {
	if w.path == "" {
		return ""
	}
	pair, ok := pairIn(w, w.branch)
	if !ok {
		return ""
	}
	owner, _, _ := strings.Cut(pair.base, "/")
	return owner
}

// aiLang is the language w's descriptor is written in: the map's row for the
// owner of its repo, else the map's default, else ASMETA_LANG, else English.
// Spanish has its own prompt wording; any other language is asked for by
// name in the English prompt.
func aiLang(w *workspace) (lang string, spanish bool) {
	owners, def := loadLangMap()
	lang = def
	if len(owners) > 0 {
		if l, ok := owners[repoOwner(w)]; ok {
			lang = l
		}
	}
	if lang == "" {
		lang = os.Getenv("ASMETA_LANG")
	}
	return normalizeLang(lang)
}

// normalizeLang gives the spellings of English and Spanish one name each,
// so they share cache keys; any other language is kept as written.
func normalizeLang(lang string) (string, bool) {
	lang = strings.TrimSpace(lang)
	switch strings.ToLower(lang) {
	case "", "en", "english", "inglés", "ingles":
		return aiEnglishName, false
	case "es", "spanish", "español", "espanol":
		return "español", true
	}
	return lang, false
}
