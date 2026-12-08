package engine

import (
	"context"
	"testing"
	"time"

	"github.com/utkuozdemir/gh-pr-lander/internal/config"
	"github.com/utkuozdemir/gh-pr-lander/internal/github"
	"github.com/utkuozdemir/gh-pr-lander/internal/pr"
)

// fakeClient is a no-op Client used to exercise the state without any network.
type fakeClient struct {
	mergeErr error
	// refresh is what GitHub answers when automerge asks for the PR's reviews
	// and comments right before a merge. Without it nothing has changed.
	refresh func(pr.PR) (pr.PR, error)
}

func (f fakeClient) RefreshReviews(_ context.Context, p pr.PR) (pr.PR, error) {
	if f.refresh == nil {
		return p, nil
	}

	return f.refresh(p)
}

func (f fakeClient) FastForwardMerge(context.Context, string, string, string) error {
	return f.mergeErr
}

func (f fakeClient) FailedWorkflowRunsSummary(context.Context, string, string) (github.WorkflowSummary, error) {
	return github.WorkflowSummary{}, nil
}
func (f fakeClient) RerunFailedJobs(context.Context, string, string) error     { return nil }
func (f fakeClient) ApproveWorkflowRuns(context.Context, string, string) error { return nil }
func (f fakeClient) GetPRState(context.Context, string, int) (github.PRState, error) {
	return github.PRState{}, nil
}
func (f fakeClient) DeleteBranch(context.Context, string, string) error { return nil }
func (f fakeClient) Username() string                                   { return "" }

// testState is a state with one PR and every switch off.
func testState(t *testing.T, p pr.PR) *State {
	t.Helper()

	return &State{
		Client: fakeClient{},
		Config: config.Config{
			DataDir:        t.TempDir(),
			PollInterval:   2 * time.Minute,
			AutoCooldown:   time.Hour,
			AutoMaxRetries: 3,
		},
		PRs:              []pr.PR{p},
		AutoMerge:        map[string]bool{},
		MinApprovals:     map[string]int{},
		AnyComments:      map[string]bool{},
		Delays:           map[string]time.Duration{},
		AutoRerun:        map[string]bool{},
		LastAutoRerun:    map[string]time.Time{},
		Hidden:           map[string]bool{},
		LastRerun:        map[string]time.Time{},
		MergeFailed:      map[string]bool{},
		RerunFailed:      map[string]bool{},
		LastAutoCheck:    map[string]time.Time{},
		RerunInFlight:    map[string]time.Time{},
		RerunInFlightSHA: map[string]string{},
	}
}

func TestTogglePausedPersistsAndSurvivesCleanup(t *testing.T) {
	cfg := config.Config{DataDir: t.TempDir(), PollInterval: 2 * time.Minute}

	s, err := New(cfg, fakeClient{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if s.Paused {
		t.Fatal("expected paused to default to false")
	}

	paused, err := s.TogglePaused()
	if err != nil || !paused || !s.Paused {
		t.Fatalf("expected paused=true after toggle, got %v (state %v), err %v", paused, s.Paused, err)
	}

	// Reloading from db.yaml preserves the paused state.
	reloaded, err := New(cfg, fakeClient{})
	if err != nil || !reloaded.Paused {
		t.Fatalf("expected reloaded state to be paused, got %v, err %v", reloaded.Paused, err)
	}

	// cleanupAuto (dropping gone PRs) never clears instance-wide pause.
	reloaded.AutoMerge["org/repo#1"] = true
	reloaded.RecentlyMerged["org/repo#1"] = &MergedPR{
		PR:        pr.PR{Repo: "org/repo", Number: 1},
		Confirmed: true,
	}

	if err := reloaded.cleanupAuto(); err != nil {
		t.Fatalf("cleanupAuto: %v", err)
	}

	if !reloaded.Paused {
		t.Fatal("cleanupAuto should not clear paused")
	}

	paused, err = reloaded.TogglePaused()
	if err != nil || paused || reloaded.Paused {
		t.Fatalf("expected paused=false after second toggle, got %v, err %v", paused, err)
	}

	// SetPaused is idempotent and reports whether the state changed.
	if changed, err := reloaded.SetPaused(false); err != nil || changed {
		t.Fatalf("expected no-op SetPaused(false), got changed=%v, err=%v", changed, err)
	}

	if changed, err := reloaded.SetPaused(true); err != nil || !changed || !reloaded.Paused {
		t.Fatalf("expected changed=true on SetPaused(true), got changed=%v, err=%v", changed, err)
	}
}
