package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// setHomeDir points os.UserHomeDir at an empty directory and returns it.
func setHomeDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", root)
	} else {
		t.Setenv("HOME", root)
	}
	return root
}

// scopedConfig is a config one server wide, holding an entry that names its
// transport the way Cursor requires.
const scopedConfig = `{"mcpServers":{"srv":{"type":"stdio","command":"npx","args":["-y","@scope/srv"]}}}`

func writeScopedConfig(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(scopedConfig), 0o600); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// TestWrapClientsAreRegistered checks every client against where its own
// documentation says it keeps each config. A path that drifts from the client
// edits a file the client never reads, and reports success.
func TestWrapClientsAreRegistered(t *testing.T) {
	home := setHomeDir(t)
	t.Setenv("COPILOT_HOME", "")
	project := t.TempDir()
	t.Chdir(project)
	desktop, err := os.UserConfigDir()
	if err != nil {
		t.Skipf("no user config dir on this machine: %v", err)
	}

	for _, tc := range []struct {
		client, display  string
		userFile         string
		projectSub, hint string
	}{
		{"claude-desktop", "Claude Desktop", filepath.Join(desktop, "Claude", "claude_desktop_config.json"), "", "quit Claude Desktop completely"},
		{"claude-code", "Claude Code", filepath.Join(home, ".claude.json"), ".mcp.json", "/mcp"},
		{"cursor", "Cursor", filepath.Join(home, ".cursor", "mcp.json"), filepath.Join(".cursor", "mcp.json"), "restart Cursor"},
		{"copilot", "GitHub Copilot", filepath.Join(home, ".copilot", "mcp-config.json"), ".mcp.json", "VS Code"},
	} {
		t.Run(tc.client, func(t *testing.T) {
			client, err := lookupWrapClient(tc.client)
			if err != nil {
				t.Fatal(err)
			}
			if client.display != tc.display || client.serversKey != "mcpServers" || !strings.Contains(client.restartHint, tc.hint) {
				t.Fatalf("%s is registered wrong: %+v", tc.client, client)
			}
			user, err := client.configPath()
			if err != nil {
				t.Fatal(err)
			}
			if user != tc.userFile {
				t.Fatalf("user config = %q, want %q", user, tc.userFile)
			}
			if tc.projectSub == "" {
				if client.projectPath != nil {
					t.Fatalf("%s has the one file, so it must claim no project scope", tc.display)
				}
				return
			}
			got, err := client.projectPath()
			if err != nil {
				t.Fatal(err)
			}
			if want := filepath.Join(project, tc.projectSub); got != want {
				t.Fatalf("project config = %q, want %q", got, want)
			}
		})
	}

	// What a reader is told when the name is wrong.
	_, _, stderr := executeWrapCmd(t, newWrapCmd, "srv", "--client", "emacs", "--config", "unused.json")
	for _, want := range []string{`unknown client "emacs"`, "claude-code, claude-desktop, copilot, cursor"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr %q should name %q", stderr, want)
		}
	}
}

// TestWrapScopePicksTheConfig. With no --config, the client and the scope
// decide which file is edited, and every other file a client keeps is left
// exactly as it was.
func TestWrapScopePicksTheConfig(t *testing.T) {
	home := setHomeDir(t)
	t.Setenv("COPILOT_HOME", "")
	project := t.TempDir()
	t.Chdir(project)

	files := []string{
		filepath.Join(home, ".claude.json"),
		filepath.Join(home, ".cursor", "mcp.json"),
		filepath.Join(home, ".copilot", "mcp-config.json"),
		filepath.Join(project, ".mcp.json"),
		filepath.Join(project, ".cursor", "mcp.json"),
	}
	// stubbed, so the entry a user config gets does not depend on where the test
	// binary lives.
	orig := wrapperPath
	wrapperPath = func() string { return stubWrapperPath }
	t.Cleanup(func() { wrapperPath = orig })

	untouched := func(t *testing.T, edited string) {
		t.Helper()
		for _, path := range files {
			if path == edited {
				continue
			}
			if got := readConfig(t, path); got != scopedConfig {
				t.Fatalf("wrap edited %s as well:\n%s", path, got)
			}
		}
	}

	for _, tc := range []struct{ client, scope, edited, command string }{
		{claudeCodeClient, "user", files[0], stubWrapperPath},
		{cursorClient, "user", files[1], stubWrapperPath},
		{copilotClient, "user", files[2], stubWrapperPath},
		{claudeCodeClient, "project", files[3], "mcpsnoop"},
		{cursorClient, "project", files[4], "mcpsnoop"},
		{copilotClient, "project", files[3], "mcpsnoop"},
	} {
		t.Run(tc.client+"/"+tc.scope, func(t *testing.T) {
			// Written again per subtest: a project config comes back from unwrap
			// with its entry's keys sorted, which is the same document and not the
			// same bytes.
			for _, path := range files {
				writeScopedConfig(t, path)
			}
			out := wrapOK(t, newWrapCmd, "srv", "--client", tc.client, "--scope", tc.scope)
			command, args := readEntry(t, tc.edited, "srv")
			if want := tc.command + " -- npx -y @scope/srv"; commandLine(command, args) != want {
				t.Fatalf("after = %q, want %q", commandLine(command, args), want)
			}
			untouched(t, tc.edited)

			wrapOK(t, newUnwrapCmd, "srv", "--client", tc.client, "--scope", tc.scope)
			command, args = readEntry(t, tc.edited, "srv")
			if want := "npx -y @scope/srv"; commandLine(command, args) != want {
				t.Fatalf("after unwrap = %q, want %q", commandLine(command, args), want)
			}
			untouched(t, tc.edited)
			if tc.scope == "user" {
				// Restored from the backup, so byte for byte.
				if got := readConfig(t, tc.edited); got != scopedConfig {
					t.Fatalf("a user config must come back byte for byte:\n%s", got)
				}
				if exists(tc.edited + backupSuffix) {
					t.Fatalf("the backup must go once nothing is wrapped:\n%s", out)
				}
			} else if !sameJSON([]byte(scopedConfig), []byte(readConfig(t, tc.edited))) {
				t.Fatalf("a project config must come back as the same document:\n%s", readConfig(t, tc.edited))
			}
		})
	}
}

// TestWrapProjectScopeNamesMcpsnoopByPathAndTakesNoBackup. A project config is
// read on every machine that checks it out, so the entry cannot carry a path
// from this one, and a copy of the file must not be left where version control
// would carry it too.
func TestWrapProjectScopeNamesMcpsnoopByPathAndTakesNoBackup(t *testing.T) {
	path := newWrapTest(t, wrapFixture)
	backup := path + backupSuffix
	args := []string{"everything", "--scope", "project", "--config", path}

	out := wrapOK(t, newWrapCmd, args...)
	command, gotArgs := readEntry(t, path, "everything")
	if want := "mcpsnoop -- npx -y @modelcontextprotocol/server-everything"; commandLine(command, gotArgs) != want {
		t.Fatalf("after = %q, want %q", commandLine(command, gotArgs), want)
	}
	if exists(backup) {
		t.Fatalf("a project config must get no backup beside it:\n%s", out)
	}
	for _, want := range []string{"backup:  none", "version control"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout missing %q:\n%s", want, out)
		}
	}
	// The rest of the entry survives, and no path from this machine was written.
	wrapped := readConfig(t, path)
	if !strings.Contains(wrapped, `"env": {`) || !strings.Contains(wrapped, `"TOKEN": "secret"`) || strings.Contains(wrapped, stubWrapperPath) {
		t.Fatalf("the wrapped config is not what wrap promises:\n%s", wrapped)
	}

	out = wrapOK(t, newUnwrapCmd, args...)
	command, gotArgs = readEntry(t, path, "everything")
	if want := "npx -y @modelcontextprotocol/server-everything"; commandLine(command, gotArgs) != want {
		t.Fatalf("after unwrap = %q, want %q", commandLine(command, gotArgs), want)
	}
	if strings.Contains(out, "backup") {
		t.Fatalf("a config that never had a backup must not be described with one:\n%s", out)
	}
	if exists(backup) {
		t.Fatal("unwrap created a backup for a project config")
	}
	// Nothing to restore from, so the entry is rewritten: its keys come back in
	// alphabetical order and every other byte of the file stays.
	if !sameJSON([]byte(wrapFixture), []byte(readConfig(t, path))) {
		t.Fatalf("unwrap did not put the entry back:\n%s", readConfig(t, path))
	}
}

// TestWrapProjectScopeIsIdempotent. The note about an mcpsnoop that has moved
// compares absolute paths, and a project entry carries none.
func TestWrapProjectScopeIsIdempotent(t *testing.T) {
	path := newWrapTest(t, wrapFixture)
	wrapOK(t, newWrapCmd, "everything", "--scope", "project", "--config", path)

	out := wrapOK(t, newWrapCmd, "everything", "--scope", "project", "--config", path)
	if !strings.Contains(out, "already wrapped") || strings.Contains(out, "not this binary") {
		t.Fatalf("a second wrap must be a no-op with no note about the binary: %q", out)
	}
}

// TestWrapRefusesAScopeTheClientLacks. Claude Desktop has the one file, so a
// project scope would need a second one that does not exist. HOME is moved
// first, since the refusal has to come before any real config is read.
func TestWrapRefusesAScopeTheClientLacks(t *testing.T) {
	setHomeDir(t)
	code, _, stderr := executeWrapCmd(t, newWrapCmd, "everything", "--client", claudeDesktopClient, "--scope", "project")
	if code != 2 {
		t.Fatalf("exit %d, want 2 (stderr %q)", code, stderr)
	}
	for _, want := range []string{"Claude Desktop has no project scope", "leave --scope out"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr %q should mention %q", stderr, want)
		}
	}
}

func TestWrapRefusesAnUnknownScope(t *testing.T) {
	path := newWrapTest(t, wrapFixture)
	for _, cmd := range []func() *cobra.Command{newWrapCmd, newUnwrapCmd} {
		code, _, stderr := executeWrapCmd(t, cmd, "everything", "--scope", "team", "--config", path)
		if code != 2 || !strings.Contains(stderr, `--scope must be user or project, got "team"`) {
			t.Fatalf("exit %d, stderr %q", code, stderr)
		}
	}
	if got := readConfig(t, path); got != wrapFixture {
		t.Fatalf("a refused wrap wrote to the config:\n%s", got)
	}
}

// TestWrapProjectScopeNamesAMissingConfig. The project config is the one a
// reader is least sure about, so the error says where it looked.
func TestWrapProjectScopeNamesAMissingConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	code, _, stderr := executeWrapCmd(t, newWrapCmd, "srv", "--client", claudeCodeClient, "--scope", "project")
	if code != 1 {
		t.Fatalf("exit %d, want 1 (stderr %q)", code, stderr)
	}
	for _, want := range []string{"Claude Code", ".mcp.json", "--config"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr %q should mention %q", stderr, want)
		}
	}
}
