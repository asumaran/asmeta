package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain keeps the tests away from the language map installed on the
// machine: they see none unless they write their own.
func TestMain(m *testing.M) {
	os.Setenv("ASMETA_LANG_MAP", filepath.Join(os.TempDir(), "asmeta-no-language-map"))
	os.Exit(m.Run())
}

func TestParseLangMap(t *testing.T) {
	done := captureLog(t)
	owners, def := parseLangMap("# language per owner\n\n  # indented\r\n" +
		"Acme Spanish\r\nacme French\n" +
		"one-field\n" +
		"globex Brazilian   Portuguese\n" +
		"default  es\ndefault German\n")
	log := done()
	if len(owners) != 2 || owners["acme"] != "Spanish" || owners["globex"] != "Brazilian Portuguese" {
		t.Errorf("owners = %v", owners)
	}
	if def != "es" {
		t.Errorf("the first default wins: %q", def)
	}
	if !strings.Contains(log, `ignoring malformed line "one-field"`) {
		t.Errorf("log = %q", log)
	}
}

// gitCheckout is a repo whose remotes are the given name, url pairs.
func gitCheckout(t *testing.T, remotes ...string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	for i := 0; i+1 < len(remotes); i += 2 {
		run("remote", "add", remotes[i], remotes[i+1])
	}
	return dir
}

func TestLanguagePerOwner(t *testing.T) {
	defer func(f func() []string) { claudeHomes = f }(claudeHomes)
	claudeHomes = func() []string { return nil }
	t.Setenv("ASMETA_LANG", "")
	mapFile := filepath.Join(t.TempDir(), "languages")
	t.Setenv("ASMETA_LANG_MAP", mapFile)

	space := func(path string) *workspace {
		return &workspace{id: "w1", path: path, linked: true, branch: "feat/x", prNum: "12", prTitle: "feat: add X"}
	}
	acme := space(gitCheckout(t, "origin", "git@github.com:Acme/shop.git"))
	other := space(gitCheckout(t, "origin", "https://github.com/someone/tool.git"))
	fork := space(gitCheckout(t, "origin", "git@github.com:someone/shop.git", "upstream", "git@github.com:acme/shop.git"))
	const spanishHead, englishHead = "Resume en un descriptor muy corto, en español,", "Sum up in a very short descriptor, in English,"

	// No map file: silent, and the default language for everyone.
	done := captureLog(t)
	bare := planAI(acme)
	if log := done(); log != "" {
		t.Errorf("a missing map must be silent: %q", log)
	}
	if !strings.HasPrefix(bare.prompt, englishHead) || bare.spanish {
		t.Errorf("without a map the default stands: %q", bare.prompt)
	}

	if err := os.WriteFile(mapFile, []byte("acme es\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mapped := planAI(acme)
	if !strings.HasPrefix(mapped.prompt, spanishHead) || !mapped.spanish {
		t.Errorf("a mapped owner gets its language: %q", mapped.prompt)
	}
	if mapped.key == bare.key {
		t.Error("the key must differ per language")
	}
	if p := planAI(fork); !strings.HasPrefix(p.prompt, spanishHead) || p.key != mapped.key {
		t.Errorf("a fork takes the language of its upstream's owner: %q", p.prompt)
	}
	unmapped := planAI(other)
	if !strings.HasPrefix(unmapped.prompt, englishHead) || unmapped.key != bare.key {
		t.Errorf("an unmapped owner gets the default: %q", unmapped.prompt)
	}

	// ASMETA_LANG is the default of the owners the map does not name.
	t.Setenv("ASMETA_LANG", "Português")
	if p := planAI(other); !strings.HasPrefix(p.prompt, "Sum up in a very short descriptor, in Português,") {
		t.Errorf("ASMETA_LANG answers for an unmapped owner: %q", p.prompt)
	}
	if p := planAI(acme); p.key != mapped.key {
		t.Error("ASMETA_LANG must not change a mapped owner")
	}
	// The map's default line comes before it.
	os.WriteFile(mapFile, []byte("acme es\ndefault English\n"), 0o644)
	if p := planAI(other); p.key != bare.key {
		t.Errorf("the map's default wins over ASMETA_LANG: %q", p.prompt)
	}

	// The retry speaks the plan's language, whatever the environment says.
	stateDir = t.TempDir()
	defer func(f func(string) string) { askModel = f }(askModel)
	var prompts []string
	answers := []string{"<descriptor>Solicitudes LinkedIn con respuesta completa de más</descriptor>", "<descriptor>Añadir X</descriptor>"}
	askModel = func(p string) string {
		prompts = append(prompts, p)
		return answers[len(prompts)-1]
	}
	if !generate(acme, mapped) || len(prompts) != 2 || !strings.Contains(prompts[1], "caracteres y el máximo es 40") {
		t.Errorf("the second try is in the plan's language: %q", prompts)
	}
}
