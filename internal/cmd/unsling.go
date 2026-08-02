package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/lock"
	"github.com/steveyegge/gastown/internal/nudge"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/workspace"
)

var unslingCmd = &cobra.Command{
	Use:     "unsling [bead-id] [target]",
	Aliases: []string{"unhook"},
	GroupID: GroupWork,
	Short:   "Remove work from an agent's hook",
	Long: `Remove work from an agent's hook (the inverse of sling/hook).

With no arguments, clears your own hook. With a bead ID, cancels any queued
capacity-scheduler dispatch and detaches its durable assignee if already
hooked. With a target, operates only when that exact agent owns the bead.
Targeted unsling does not require the agent's tmux session to be running.

Examples:
  gt unsling                        # Clear my hook (whatever's there)
  gt unsling gt-abc                 # Cancel queued dispatch or unsling gt-abc
  gt unsling greenplace/joe            # Clear joe's hook
  gt unsling gt-abc greenplace/joe     # Unsling gt-abc from joe

The bead's status changes from 'hooked' back to 'open'.

Related commands:
  gt sling <bead>    # Hook + start (inverse of unsling)
  gt hook <bead>     # Hook without starting
  gt hook      # See what's on your hook`,
	Args: cobra.MaximumNArgs(2),
	RunE: runUnsling,
}

var (
	unslingDryRun bool
	unslingForce  bool
)

func init() {
	unslingCmd.Flags().BoolVarP(&unslingDryRun, "dry-run", "n", false, "Show what would be done")
	unslingCmd.Flags().BoolVarP(&unslingForce, "force", "f", false, "Unsling even if work is incomplete")
	rootCmd.AddCommand(unslingCmd)
}

func runUnsling(cmd *cobra.Command, args []string) error {
	return runUnslingWith(cmd, args, unslingDryRun, unslingForce)
}

func runUnslingWith(_ *cobra.Command, args []string, dryRun, force bool) error {
	var targetBeadID string
	var targetAgent string

	// Parse args: [bead-id] [target]
	switch len(args) {
	case 0:
		// No args - unsling self, whatever is hooked
	case 1:
		// Could be bead ID or target agent
		// If it contains "/" or is a known role, treat as target
		if isAgentTarget(args[0]) {
			targetAgent = args[0]
		} else {
			targetBeadID = args[0]
		}
	case 2:
		targetBeadID = args[0]
		targetAgent = args[1]
	}

	// Find town root before resolving durable state. Unsling deliberately does
	// not require a live tmux pane: a delayed sling may have created a polecat
	// worktree and hook even if session startup was stopped or failed.
	townRoot, err := workspace.FindFromCwd()
	if err != nil {
		return fmt.Errorf("finding town root: %w", err)
	}

	requestedAgent := ""
	if targetAgent != "" {
		requestedAgent, err = resolveUnslingAgent(targetAgent)
		if err != nil {
			return fmt.Errorf("resolving target agent: %w", err)
		}
	}

	// A bead-specific unsling is authoritative and also covers work that is
	// still queued in the capacity scheduler. The bead's durable assignee is
	// used when no target was supplied, so cancellation does not depend on the
	// caller's own hook or session.
	if targetBeadID != "" {
		return runUnslingBead(townRoot, targetBeadID, requestedAgent, dryRun, force)
	}

	// No bead was supplied: find the work currently attached to the requested
	// agent (or self). Explicit targets use identity-only resolution above,
	// which continues to work after their tmux session disappears.
	agentID := requestedAgent
	if agentID == "" {
		agentID, _, _, err = resolveSelfTarget()
		if err != nil {
			return fmt.Errorf("detecting agent identity: %w", err)
		}
	}

	// Convert agent ID to agent bead ID first, so we can use prefix-based routing
	agentBeadID := agentIDToBeadID(agentID, townRoot)
	if agentBeadID == "" {
		return fmt.Errorf("could not convert agent ID %s to bead ID", agentID)
	}

	// Resolve the correct beads directory using prefix-based routing.
	// Town-level agents (mayor, deacon) fall back to townRoot since their
	// beads use hq- prefix stored at town level.
	rigName := strings.Split(agentID, "/")[0]
	var fallbackPath string
	if rigName == "mayor" || rigName == "deacon" {
		fallbackPath = townRoot
	} else {
		fallbackPath = filepath.Join(townRoot, rigName)
	}
	beadsPath := beads.ResolveHookDir(townRoot, agentBeadID, fallbackPath)

	b := beads.New(beadsPath)

	// Find hooked bead by querying status+assignee directly (hq-l6mm5).
	// The work bead itself is the authoritative source — no need to read
	// the agent bead's hook_bead slot.
	hookedBeadID := ""
	hookedBeads, listErr := b.List(beads.ListOptions{
		Status:   beads.StatusHooked,
		Assignee: agentID,
		Priority: -1,
	})
	if listErr == nil && len(hookedBeads) > 0 {
		hookedBeadID = hookedBeads[0].ID
	}

	// Town-level fallback: rig-level agents (polecats, crew) may have hooked
	// HQ beads (hq-* prefix) stored in townRoot/.beads, not the rig's database.
	// Without this, gt unsling can't find or clear these beads, even though
	// gt mol status / gt hook (display) can see them. (gt-dtq7)
	if hookedBeadID == "" && !isTownLevelRole(agentID) && townRoot != "" {
		townB := beads.New(filepath.Join(townRoot, ".beads"))
		// Search with the exact agent ID
		if townHooked, err := townB.List(beads.ListOptions{
			Status:   beads.StatusHooked,
			Assignee: agentID,
			Priority: -1,
		}); err == nil && len(townHooked) > 0 {
			hookedBeadID = townHooked[0].ID
		} else {
			// Also search with normalized identity (mail beads use normalized form)
			normalizedID := mailNormalizedAgentID(agentID)
			if normalizedID != agentID {
				if townHooked, err := townB.List(beads.ListOptions{
					Status:   beads.StatusHooked,
					Assignee: normalizedID,
					Priority: -1,
				}); err == nil && len(townHooked) > 0 {
					hookedBeadID = townHooked[0].ID
				}
			}
		}
	}

	if hookedBeadID == "" {
		if targetAgent != "" {
			fmt.Printf("%s No work hooked for %s\n", style.Dim.Render("ℹ"), agentID)
		} else {
			fmt.Printf("%s Nothing on your hook\n", style.Dim.Render("ℹ"))
		}
		return nil
	}

	return runUnslingBead(townRoot, hookedBeadID, agentID, dryRun, force)
}

// resolveUnslingAgent resolves a target to its canonical durable assignee
// identity without consulting tmux. Unsling only mutates beads and scheduler
// contexts, so requiring a pane makes stopped or failed-start polecats
// impossible to recover.
func resolveUnslingAgent(target string) (string, error) {
	sessionName, err := resolveRoleToSession(target)
	if err != nil {
		return "", err
	}
	agentID, ok := sessionNameToCanonicalAddress(sessionName, target)
	if !ok || agentID == "" {
		return "", fmt.Errorf("cannot determine durable identity for %q", target)
	}
	return agentID, nil
}

type unslingPlan struct {
	beadID   string
	agentID  string
	detach   bool
	contexts []slingContextRecord
	convoys  []string
}

// runUnslingBead cancels both queued scheduler state and any materialized hook.
// The scheduler lock is acquired before the per-bead sling lock, matching the
// scheduler's lock order. Once both locks are held, no delayed continuation can
// attach the bead after unsling returns.
func runUnslingBead(townRoot, beadID, requestedAgent string, dryRun, force bool) error {
	if dryRun {
		plan, err := buildUnslingPlan(townRoot, beadID, requestedAgent, force)
		if err != nil {
			return err
		}
		printUnslingPlan(plan, true)
		return nil
	}

	release, err := acquireUnslingLifecycleLocks(townRoot, beadID)
	if err != nil {
		return err
	}
	defer release()

	// Read and validate all candidates only after serialization. In particular,
	// a mismatched explicit target must fail before closing a scheduler context
	// or changing the work bead.
	plan, err := buildUnslingPlan(townRoot, beadID, requestedAgent, force)
	if err != nil {
		return err
	}
	if !plan.detach && len(plan.contexts) == 0 && len(plan.convoys) == 0 {
		fmt.Printf("%s Bead %s is not queued or hooked\n", style.Dim.Render("ℹ"), beadID)
		return nil
	}

	printUnslingPlan(plan, false)
	for _, convoyID := range plan.convoys {
		if err := removeTrackingRelationFn(townRoot, convoyID, beadID); err != nil {
			return fmt.Errorf("removing %s from convoy %s: %w", beadID, convoyID, err)
		}
	}
	for _, ctx := range plan.contexts {
		if err := beadsForContextRecord(ctx).CloseSlingContext(ctx.issue.ID, "unslung"); err != nil {
			return fmt.Errorf("canceling delayed dispatch context %s: %w", ctx.issue.ID, err)
		}
	}

	if plan.detach {
		hookedBeadPath := beads.ResolveHookDir(townRoot, beadID, "")
		hookedB := beads.New(hookedBeadPath)
		openStatus := "open"
		emptyAssignee := ""
		if err := hookedB.Update(beadID, beads.UpdateOptions{
			Status:   &openStatus,
			Assignee: &emptyAssignee,
		}); err != nil {
			return fmt.Errorf("returning bead %s to open: %w", beadID, err)
		}

		_ = events.LogFeed(events.TypeUnhook, plan.agentID, events.UnhookPayload(beadID))
		if plan.agentID == "mayor/" {
			message := fmt.Sprintf("Hook updated: cleared bead %s", beadID)
			_ = nudge.Enqueue(townRoot, "hq-mayor", nudge.QueuedNudge{
				Sender:   "unsling",
				Message:  message,
				Priority: nudge.PriorityNormal,
			})
		}
	}

	fmt.Printf("%s Work unslung; source, worktree, and branch preserved\n", style.Bold.Render("✓"))
	return nil
}

func buildUnslingPlan(townRoot, beadID, requestedAgent string, force bool) (*unslingPlan, error) {
	contexts, err := matchingSlingContextRecords(townRoot, beadID)
	if err != nil {
		return nil, fmt.Errorf("checking delayed dispatch state: %w", err)
	}
	convoys, err := openConvoysTrackingBead(townRoot, beadID)
	if err != nil {
		return nil, fmt.Errorf("checking convoy dispatch state: %w", err)
	}

	info, err := getBeadInfoFromTownRoot(townRoot, beadID)
	if err != nil {
		return nil, err
	}
	plan := &unslingPlan{
		beadID:   beadID,
		agentID:  info.Assignee,
		contexts: contexts,
		convoys:  convoys,
	}

	active := info.Status == string(beads.StatusHooked) || info.Status == "in_progress"
	if requestedAgent != "" {
		switch {
		case info.Assignee == "" && len(contexts) > 0:
			return nil, fmt.Errorf("bead %s is queued but has no durable assignee; omit the target to cancel it safely", beadID)
		case info.Assignee == "":
			return nil, fmt.Errorf("bead %s is not assigned to %s", beadID, requestedAgent)
		case info.Assignee != requestedAgent:
			return nil, fmt.Errorf("refusing to unsling unsafe candidate %s: bead %s is assigned to %s", requestedAgent, beadID, info.Assignee)
		}
	}

	if active {
		plan.detach = true
		if !force {
			return nil, fmt.Errorf("hooked work %s is incomplete (%s)\n  Use --force to unsling anyway", beadID, info.Title)
		}
		return plan, nil
	}

	if info.Assignee != "" {
		return nil, fmt.Errorf("refusing to mutate bead %s in status %s with assignee %s", beadID, info.Status, info.Assignee)
	}
	if len(contexts) == 0 && len(convoys) == 0 {
		return plan, nil
	}
	if info.Status == "closed" || info.Status == "tombstone" || info.Status == "pinned" {
		return nil, fmt.Errorf("refusing to cancel delayed dispatch for bead %s in status %s", beadID, info.Status)
	}
	return plan, nil
}

func matchingSlingContextRecords(townRoot, beadID string) ([]slingContextRecord, error) {
	contexts, err := listAllSlingContextRecords(townRoot)
	if err != nil {
		return nil, err
	}
	var matches []slingContextRecord
	for _, ctx := range contexts {
		fields := beads.ParseSlingContextFields(ctx.issue.Description)
		if fields != nil && fields.WorkBeadID == beadID {
			matches = append(matches, ctx)
		}
	}
	return matches, nil
}

// openConvoysTrackingBead returns every open convoy that could mechanically
// re-feed beadID after its scheduler context is closed. Unsling removes these
// tracking relations while holding the bead lock; the convoy itself and any
// other tracked work remain intact.
func openConvoysTrackingBead(townRoot, beadID string) ([]string, error) {
	townBeads := filepath.Join(townRoot, ".beads")
	trackerIDs, err := bdDepListRawIDs(townBeads, beadID, "up", "tracks")
	if err != nil {
		return nil, err
	}
	var convoyIDs []string
	seen := make(map[string]bool)
	for _, trackerID := range trackerIDs {
		if trackerID == "" || seen[trackerID] {
			continue
		}
		info, err := getBeadInfoFromTownRoot(townRoot, trackerID)
		if err != nil {
			return nil, fmt.Errorf("validating tracker %s: %w", trackerID, err)
		}
		if info.Status == "open" && isConvoyIssue(info.IssueType, info.Labels) {
			seen[trackerID] = true
			convoyIDs = append(convoyIDs, trackerID)
		}
	}
	return convoyIDs, nil
}

func printUnslingPlan(plan *unslingPlan, dryRun bool) {
	prefix := ""
	if dryRun {
		prefix = "Would "
	}
	if len(plan.contexts) > 0 {
		fmt.Printf("%scancel %d delayed dispatch context(s) for %s\n", prefix, len(plan.contexts), plan.beadID)
	}
	if len(plan.convoys) > 0 {
		fmt.Printf("%sremove %s from %d open convoy(s) to prevent re-dispatch\n", prefix, plan.beadID, len(plan.convoys))
	}
	if plan.detach {
		fmt.Printf("%sunsling %s from %s and return the bead to open\n", prefix, plan.beadID, plan.agentID)
	}
	if dryRun && !plan.detach && len(plan.contexts) == 0 && len(plan.convoys) == 0 {
		fmt.Printf("Bead %s is not queued or hooked\n", plan.beadID)
	}
}

func acquireUnslingLifecycleLocks(townRoot, beadID string) (func(), error) {
	runtimeDir := filepath.Join(townRoot, ".runtime")
	if err := os.MkdirAll(runtimeDir, 0755); err != nil {
		return nil, fmt.Errorf("creating runtime lock dir: %w", err)
	}

	releaseScheduler, err := acquireUnslingLock(filepath.Join(runtimeDir, "scheduler-dispatch.lock"), "scheduler dispatch")
	if err != nil {
		return nil, err
	}
	releaseBead, err := acquireUnslingLock(slingBeadLockPath(townRoot, beadID), "sling for bead "+beadID)
	if err != nil {
		releaseScheduler()
		return nil, err
	}
	return func() {
		releaseBead()
		releaseScheduler()
	}, nil
}

func acquireUnslingLock(path, description string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, fmt.Errorf("creating lock dir for %s: %w", description, err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		release, acquired, err := lock.FlockTryAcquire(path)
		if err != nil {
			return nil, fmt.Errorf("acquiring %s lock: %w", description, err)
		}
		if acquired {
			return release, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for %s to finish; no state was changed", description)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// mailNormalizedAgentID normalizes crew/polecats path to the canonical form
// used by sendHandoffMail (via mail.AddressToIdentity).
// "rig/crew/name" → "rig/name", "rig/polecats/name" → "rig/name".
func mailNormalizedAgentID(agentID string) string {
	parts := strings.Split(agentID, "/")
	if len(parts) == 3 && (parts[1] == "crew" || parts[1] == "polecats") {
		return parts[0] + "/" + parts[2]
	}
	return agentID
}

// isAgentTarget checks if a string looks like an agent target rather than a bead ID.
// Agent targets contain "/" or are known role names.
func isAgentTarget(s string) bool {
	// Contains "/" means it's a path like "greenplace/joe"
	for _, c := range s {
		if c == '/' {
			return true
		}
	}

	// Known role names
	switch s {
	case constants.RoleMayor, constants.RoleDeacon, constants.RoleWitness, constants.RoleRefinery, constants.RoleCrew:
		return true
	}

	return false
}
