//go:build integration

package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat"
)

var poolRecoveryTestCounter atomic.Int32

func TestPolecatPoolInitPersistsCleanRecoveryState(t *testing.T) {
	if _, err := exec.LookPath("bd"); err != nil {
		t.Skip("bd not installed")
	}
	requireDoltServer(t)
	testPort := os.Getenv("GT_DOLT_PORT")
	for _, name := range []string{"BEADS_DOLT_PORT", "BEADS_DOLT_SERVER_PORT"} {
		t.Setenv(name, testPort)
	}

	townRoot, rigPath, rigPrefix := setupPoolRecoveryTown(t)
	oldCWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldCWD) })
	if err := os.Chdir(townRoot); err != nil {
		t.Fatal(err)
	}

	oldSize, oldDryRun := polecatPoolInitSize, polecatPoolInitDryRun
	polecatPoolInitSize, polecatPoolInitDryRun = 1, false
	t.Cleanup(func() {
		polecatPoolInitSize, polecatPoolInitDryRun = oldSize, oldDryRun
	})

	poolOutput := captureStdout(t, func() {
		if err := runPolecatPoolInit(nil, []string{"testrig"}); err != nil {
			t.Fatalf("pool-init: %v", err)
		}
	})
	if !strings.Contains(poolOutput, "Pool initialized: 1 created") {
		t.Fatalf("pool-init output missing creation result:\n%s", poolOutput)
	}

	agentID := beads.PolecatBeadIDWithPrefix(rigPrefix, "testrig", "freshslot")
	_, fields, err := beads.New(rigPath).GetAgentBead(agentID)
	if err != nil {
		t.Fatalf("reload fresh agent bead: %v", err)
	}
	if fields.AgentState != string(beads.AgentStateIdle) || fields.CleanupStatus != string(polecat.CleanupClean) {
		t.Fatalf("persisted fresh lifecycle = state %q cleanup %q, want idle/clean", fields.AgentState, fields.CleanupStatus)
	}

	reloaded, _, err := getPolecatManager("testrig")
	if err != nil {
		t.Fatalf("reload polecat manager: %v", err)
	}
	fresh, err := reloaded.Get("freshslot")
	if err != nil {
		t.Fatalf("reload fresh slot: %v", err)
	}
	if fresh.State != polecat.StateIdle {
		t.Fatalf("reloaded fresh slot state = %q, want idle", fresh.State)
	}

	freshRecovery := runCheckRecoveryOutput(t, "testrig/freshslot")
	for _, want := range []string{"Cleanup Status:  clean", "Verdict:         SAFE_TO_NUKE", "Safe to nuke - no work at risk"} {
		if !strings.Contains(freshRecovery, want) {
			t.Fatalf("fresh check-recovery output missing %q:\n%s", want, freshRecovery)
		}
	}

	legacy, err := reloaded.Add("legacyslot")
	if err != nil {
		t.Fatalf("create legacy slot fixture: %v", err)
	}
	if err := reloaded.SetAgentStateWithRetry("legacyslot", "idle"); err != nil {
		t.Fatalf("persist legacy idle state: %v", err)
	}

	legacyID := beads.PolecatBeadIDWithPrefix(rigPrefix, "testrig", "legacyslot")
	_, legacyFields, err := beads.New(rigPath).GetAgentBead(legacyID)
	if err != nil {
		t.Fatalf("reload legacy agent bead: %v", err)
	}
	if legacyFields.CleanupStatus != "" {
		t.Fatalf("legacy fixture unexpectedly has cleanup status %q", legacyFields.CleanupStatus)
	}
	if legacy.ClonePath == "" {
		t.Fatal("legacy production fixture has empty clone path")
	}

	missingRecovery := runCheckRecoveryOutput(t, "testrig/legacyslot")
	for _, want := range []string{"Verdict:         NEEDS_RECOVERY", "cleanup_status=<missing>"} {
		if !strings.Contains(missingRecovery, want) {
			t.Fatalf("legacy missing check-recovery output missing %q:\n%s", want, missingRecovery)
		}
	}

	if err := reloaded.SetAgentCleanupStatusWithRetry("legacyslot", polecat.CleanupUncommitted); err != nil {
		t.Fatalf("persist dirty legacy cleanup state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacy.ClonePath, "legacy-dirty.txt"), []byte("uncommitted legacy work\n"), 0644); err != nil {
		t.Fatalf("dirty legacy worktree: %v", err)
	}
	dirtyRecovery := runCheckRecoveryOutput(t, "testrig/legacyslot")
	for _, want := range []string{"Cleanup Status:  has_uncommitted", "Verdict:         NEEDS_RECOVERY", "cleanup_status=has_uncommitted", "git_state=has_uncommitted"} {
		if !strings.Contains(dirtyRecovery, want) {
			t.Fatalf("legacy dirty check-recovery output missing %q:\n%s", want, dirtyRecovery)
		}
	}
}

func runCheckRecoveryOutput(t *testing.T, target string) string {
	t.Helper()
	oldJSON, oldReconcile := polecatCheckRecoveryJSON, polecatCheckRecoveryReconcileCleanup
	polecatCheckRecoveryJSON, polecatCheckRecoveryReconcileCleanup = false, false
	t.Cleanup(func() {
		polecatCheckRecoveryJSON, polecatCheckRecoveryReconcileCleanup = oldJSON, oldReconcile
	})
	return captureStdout(t, func() {
		if err := runPolecatCheckRecovery(nil, []string{target}); err != nil {
			t.Fatalf("check-recovery %s: %v", target, err)
		}
	})
}

func setupPoolRecoveryTown(t *testing.T) (townRoot, rigPath, rigPrefix string) {
	t.Helper()
	n := poolRecoveryTestCounter.Add(1)
	hqPrefix := fmt.Sprintf("ph%d", n)
	rigPrefix = fmt.Sprintf("pr%d", n)

	var err error
	townRoot, err = filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", townRoot)
	configureTestGitIdentity(t, townRoot)

	mayorDir := filepath.Join(townRoot, "mayor")
	rigPath = filepath.Join(townRoot, "testrig")
	for _, dir := range []string{mayorDir, rigPath} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := config.SaveTownConfig(filepath.Join(mayorDir, "town.json"), &config.TownConfig{
		Type: "town", Version: config.CurrentTownVersion, Name: "pool-recovery-test",
	}); err != nil {
		t.Fatalf("save town config: %v", err)
	}
	if err := config.SaveRigsConfig(filepath.Join(mayorDir, "rigs.json"), &config.RigsConfig{
		Version: config.CurrentRigsVersion,
		Rigs: map[string]config.RigEntry{
			"testrig": {GitURL: "local", BeadsConfig: &config.BeadsConfig{Repo: "local", Prefix: rigPrefix}},
		},
	}); err != nil {
		t.Fatalf("save rigs config: %v", err)
	}
	rigConfig := fmt.Sprintf(`{"type":"rig","version":1,"name":"testrig","default_branch":"main","polecat_pool_size":1,"polecat_names":["freshslot"],"beads":{"prefix":%q}}`, rigPrefix)
	if err := os.WriteFile(filepath.Join(rigPath, "config.json"), []byte(rigConfig), 0644); err != nil {
		t.Fatalf("write rig config: %v", err)
	}

	initBeadsDBWithPrefix(t, townRoot, hqPrefix)
	rigBeadsDir := filepath.Join(rigPath, ".beads")
	if err := os.MkdirAll(rigBeadsDir, 0755); err != nil {
		t.Fatalf("mkdir rig beads: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rigBeadsDir, "config.yaml"), []byte("prefix: "+rigPrefix+"\n"), 0644); err != nil {
		t.Fatalf("write rig beads config: %v", err)
	}
	initBeadsDBWithPrefix(t, rigPath, rigPrefix)
	if err := beads.WriteRoutes(filepath.Join(townRoot, ".beads"), []beads.Route{
		{Prefix: hqPrefix + "-", Path: "."},
		{Prefix: rigPrefix + "-", Path: "testrig"},
	}); err != nil {
		t.Fatalf("write routes: %v", err)
	}

	seed := filepath.Join(townRoot, "seed")
	remote := filepath.Join(townRoot, "remote.git")
	runCmd(t, townRoot, "git", "init", "-b", "main", seed)
	runCmd(t, seed, "git", "config", "user.email", "test@example.com")
	runCmd(t, seed, "git", "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("pool recovery fixture\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, ".gitignore"), []byte("CLAUDE.md\nPRIME.md\n.beads/\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runCmd(t, seed, "git", "add", "README.md", ".gitignore")
	runCmd(t, seed, "git", "commit", "-m", "initial")
	runCmd(t, townRoot, "git", "init", "--bare", remote)
	runCmd(t, seed, "git", "remote", "add", "origin", remote)
	runCmd(t, seed, "git", "push", "-u", "origin", "main")
	rigRepo := filepath.Join(rigPath, ".repo.git")
	runCmd(t, townRoot, "git", "clone", "--bare", remote, rigRepo)
	runCmd(t, rigRepo, "git", "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	runCmd(t, rigRepo, "git", "fetch", "origin")

	return townRoot, rigPath, rigPrefix
}
