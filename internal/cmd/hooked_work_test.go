package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

func TestResolveHookLookupWorkDirUsesRouteOwnedRigDir(t *testing.T) {
	townRoot := t.TempDir()
	townBeadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(townBeadsDir, 0755); err != nil {
		t.Fatalf("mkdir town beads: %v", err)
	}
	rigDir := filepath.Join(townRoot, "gastown", "mayor", "rig")
	if err := os.MkdirAll(filepath.Join(rigDir, ".beads"), 0755); err != nil {
		t.Fatalf("mkdir rig beads: %v", err)
	}
	if err := beads.WriteRoutes(townBeadsDir, []beads.Route{
		{Prefix: "hq-", Path: "."},
		{Prefix: "gt-", Path: "gastown/mayor/rig"},
	}); err != nil {
		t.Fatalf("write routes: %v", err)
	}

	localWorkDir := filepath.Join(townRoot, "gastown", "polecats", "toast")
	got := resolveHookLookupWorkDir(localWorkDir, "gastown/refinery", townRoot)
	if got != rigDir {
		t.Fatalf("resolveHookLookupWorkDir() = %q, want %q", got, rigDir)
	}
}

func TestResolveHookLookupWorkDirLeavesTownLevelTargetLocal(t *testing.T) {
	workDir := filepath.Join(t.TempDir(), "mayor")
	got := resolveHookLookupWorkDir(workDir, "mayor/", t.TempDir())
	if got != workDir {
		t.Fatalf("resolveHookLookupWorkDir() = %q, want %q", got, workDir)
	}
}

func TestResolveHookLookupWorkDirRejectsUnsafeTargetPath(t *testing.T) {
	workDir := filepath.Join(t.TempDir(), "gastown", "polecats", "toast")
	townRoot := t.TempDir()

	for _, target := range []string{"..", "../x", "gastown/../x", "/tmp/x", `gastown\..\x`, "."} {
		t.Run(target, func(t *testing.T) {
			got := resolveHookLookupWorkDir(workDir, target, townRoot)
			if got != workDir {
				t.Fatalf("resolveHookLookupWorkDir(%q) = %q, want local %q", target, got, workDir)
			}
		})
	}
}

func TestResolveHookLookupWorkDirIgnoresEscapingRoute(t *testing.T) {
	townRoot := t.TempDir()
	townBeadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(townBeadsDir, 0755); err != nil {
		t.Fatalf("mkdir town beads: %v", err)
	}
	if err := beads.WriteRoutes(townBeadsDir, []beads.Route{
		{Prefix: "gt-", Path: "gastown/../../outside"},
	}); err != nil {
		t.Fatalf("write routes: %v", err)
	}

	workDir := filepath.Join(townRoot, "gastown", "polecats", "toast")
	got := resolveHookLookupWorkDir(workDir, "gastown/refinery", townRoot)
	want := filepath.Join(townRoot, "gastown")
	if got != want {
		t.Fatalf("resolveHookLookupWorkDir() = %q, want safe fallback %q", got, want)
	}
}

func TestResolveHookLookupWorkDirUsesSafeUnknownRigFallback(t *testing.T) {
	townRoot := t.TempDir()
	workDir := filepath.Join(townRoot, "gastown", "polecats", "toast")
	got := resolveHookLookupWorkDir(workDir, "other/refinery", townRoot)
	want := filepath.Join(townRoot, "other")
	if got != want {
		t.Fatalf("resolveHookLookupWorkDir() = %q, want %q", got, want)
	}
}

func TestActiveWorkStatusesPreferHookedOverInProgress(t *testing.T) {
	got := activeWorkStatuses()
	want := []string{beads.StatusHooked, string(beads.StatusInProgress)}
	if len(got) != len(want) {
		t.Fatalf("activeWorkStatuses length = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("activeWorkStatuses()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestActiveWorkMergeBeadListsDedupeAndSort(t *testing.T) {
	primary := []*beads.Issue{
		{ID: "gt-older", UpdatedAt: "2026-01-01T00:00:00Z"},
		{ID: "gt-same", UpdatedAt: "2026-01-02T00:00:00Z", Title: "durable"},
		{ID: "gt-whole", UpdatedAt: "2026-01-03T00:00:00Z"},
	}
	secondary := []*beads.Issue{
		{ID: "gt-fractional", UpdatedAt: "2026-01-03T00:00:00.1Z"},
		{ID: "gt-same", UpdatedAt: "2026-01-04T00:00:00Z", Title: "wisp"},
	}

	got := mergeBeadLists(primary, secondary)
	if len(got) != 4 {
		t.Fatalf("mergeBeadLists length = %d, want 4", len(got))
	}

	wantIDs := []string{"gt-fractional", "gt-whole", "gt-same", "gt-older"}
	for i, want := range wantIDs {
		if got[i].ID != want {
			t.Fatalf("mergeBeadLists[%d].ID = %q, want %q (all=%v)", i, got[i].ID, want, got)
		}
	}
	if got[2].Title != "durable" {
		t.Fatalf("duplicate should keep primary issue, got title %q", got[2].Title)
	}
}

func TestListAssignedActiveWorkWithFallbackReturnsHQWorkDuringPrimaryCircuitError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mock bd script uses POSIX shell")
	}

	root := t.TempDir()
	primaryDir := filepath.Join(root, "rig", ".beads")
	fallbackDir := filepath.Join(root, "town", ".beads")
	for dir, database := range map[string]string{
		primaryDir:  "gastown",
		fallbackDir: "hq",
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		metadata := []byte(`{"dolt_database":"` + database + `"}`)
		if err := os.WriteFile(filepath.Join(dir, "metadata.json"), metadata, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "bd.log")
	script := `#!/bin/sh
printf '%s|%s\n' "$BEADS_DOLT_SERVER_DATABASE" "$*" >> "` + logPath + `"
case "$BEADS_DOLT_SERVER_DATABASE" in
  gastown)
    echo "circuit breaker is open" >&2
    exit 1
    ;;
  hq)
    case " $* " in
      *" --ephemeral "*) printf '%s\n' '[]' ;;
      *) printf '%s\n' '[{"id":"hq-handoff1","title":"HQ handoff","status":"hooked","assignee":"gastown/polecats/ghoul"}]' ;;
    esac
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(binDir, "bd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BEADS_DOLT_SERVER_DATABASE", "stale")

	work, err := listAssignedActiveWorkWithFallback(
		beads.New(primaryDir),
		beads.New(fallbackDir),
		"gastown/polecats/ghoul",
	)
	if err != nil {
		t.Fatalf("fallback lookup returned primary circuit error despite HQ work: %v", err)
	}
	if len(work) != 1 || work[0].ID != "hq-handoff1" {
		t.Fatalf("fallback work = %#v, want hq-handoff1", work)
	}

	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(logData)
	if !strings.Contains(log, "gastown|list ") || !strings.Contains(log, "hq|list ") {
		t.Fatalf("lookup did not query both canonical databases:\n%s", log)
	}
	if strings.Contains(log, "gt|") || strings.Contains(log, "mo|") {
		t.Fatalf("lookup attempted an invalid short database:\n%s", log)
	}
}
