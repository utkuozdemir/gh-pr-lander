package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/utkuozdemir/gh-pr-lander/internal/config"
	"github.com/utkuozdemir/gh-pr-lander/internal/engine"
	"github.com/utkuozdemir/gh-pr-lander/internal/github"
	"github.com/utkuozdemir/gh-pr-lander/internal/hint"
	"github.com/utkuozdemir/gh-pr-lander/internal/pr"
	"github.com/utkuozdemir/gh-pr-lander/internal/store"
)

// fakeClient is a no-op Client used to exercise the model without any network.
type fakeClient struct {
	username string
	mergeErr error
}

func (f fakeClient) FastForwardMerge(context.Context, string, string, string) error {
	return f.mergeErr
}

func (f fakeClient) RefreshReviews(_ context.Context, p pr.PR) (pr.PR, error) { return p, nil }

func (f fakeClient) FailedWorkflowRunsSummary(context.Context, string, string) (github.WorkflowSummary, error) {
	return github.WorkflowSummary{}, nil
}
func (f fakeClient) RerunFailedJobs(context.Context, string, string) error     { return nil }
func (f fakeClient) ApproveWorkflowRuns(context.Context, string, string) error { return nil }
func (f fakeClient) GetPRState(context.Context, string, int) (github.PRState, error) {
	return github.PRState{}, nil
}
func (f fakeClient) DeleteBranch(context.Context, string, string) error { return nil }
func (f fakeClient) Username() string                                   { return f.username }

func TestMergedCheckErrorDoesNotConfirmClosed(t *testing.T) {
	key := "org/repo#1"
	m := model{
		State: &engine.State{
			Client: fakeClient{},
			RecentlyMerged: map[string]*engine.MergedPR{
				key: {PR: pr.PR{Repo: "org/repo", Number: 1}, GoneAt: time.Now()},
			},
		},
	}

	updated, _ := m.Update(engine.MergedCheckResult{PRKey: key, Err: errors.New("boom")})
	got := updated.(model)

	if got.RecentlyMerged[key].Confirmed {
		t.Fatal("error result should not confirm merged/closed state")
	}
}

func TestMergedCheckConfirmsMergeWhenOnlyCleanupFailed(t *testing.T) {
	m := model{
		State: &engine.State{
			RecentlyMerged: map[string]*engine.MergedPR{"org/repo#1": {PR: pr.PR{Repo: "org/repo", Number: 1}}},
		},
	}

	updated, _ := m.Update(engine.MergedCheckResult{PRKey: "org/repo#1", Merged: true, Err: errors.New("422")})

	if mp := updated.(model).RecentlyMerged["org/repo#1"]; !mp.Confirmed || !mp.Merged {
		t.Fatalf("expected the merge to be confirmed, got %+v", mp)
	}
}

func TestMergedCheckOpenRemovesGoneEntry(t *testing.T) {
	key := "org/repo#1"
	m := model{
		State: &engine.State{
			Client: fakeClient{},
			RecentlyMerged: map[string]*engine.MergedPR{
				key: {PR: pr.PR{Repo: "org/repo", Number: 1}, GoneAt: time.Now()},
			},
		},
	}

	updated, _ := m.Update(engine.MergedCheckResult{PRKey: key, Open: true})
	got := updated.(model)

	if _, ok := got.RecentlyMerged[key]; ok {
		t.Fatal("open PR should be removed from recentlyMerged")
	}
}

func TestRenderMergedItemUsesClosedDescription(t *testing.T) {
	key := "org/repo#1"
	m := model{
		State: &engine.State{
			RecentlyMerged: map[string]*engine.MergedPR{
				key: {
					PR:        pr.PR{Repo: "org/repo", Number: 1, Title: "closed"},
					GoneAt:    time.Now().Add(-time.Minute),
					Confirmed: true,
					Merged:    false,
				},
			},
		},
		width: 80,
	}

	out := m.renderMergedItem(displayItem{
		pr:     pr.PR{Repo: "org/repo", Number: 1, Title: "closed"},
		merged: true,
		goneAt: m.RecentlyMerged[key].GoneAt,
	}, false)

	if !strings.Contains(out, "CLOSED") || !strings.Contains(out, "Closed") {
		t.Fatalf("expected closed badge and description, got %q", out)
	}

	if strings.Contains(out, "Merged") {
		t.Fatalf("closed item should not say merged, got %q", out)
	}
}

func TestDoRerunChecksRejectsFailedNonActionsChecks(t *testing.T) {
	m := model{
		State: &engine.State{
			PRs: []pr.PR{{
				Repo:                    "org/repo",
				Number:                  1,
				CIStatus:                pr.CIFailed,
				FailedWorkflowRunsKnown: true,
				FailedWorkflowRuns:      0,
			}},
		},
	}

	updated, _ := m.doRerunChecks()
	got := updated.(model)

	if !strings.Contains(got.status, "No failed GitHub Actions jobs") {
		t.Fatalf("unexpected status: %q", got.status)
	}
}

func TestDoRerunChecksExplainsRunningWorkflow(t *testing.T) {
	m := model{
		State: &engine.State{
			PRs: []pr.PR{{
				Repo:                    "org/repo",
				Number:                  1,
				CIStatus:                pr.CIFailed,
				FailedWorkflowRunsKnown: true,
				FailedWorkflowRuns:      0,
				RunningWorkflowRuns:     1,
			}},
		},
	}

	updated, _ := m.doRerunChecks()
	got := updated.(model)

	if !strings.Contains(got.status, "A workflow is still running") {
		t.Fatalf("unexpected status: %q", got.status)
	}
}

func TestApproveWorkflowsOnlyForPRsAwaitingApproval(t *testing.T) {
	m := model{
		State: &engine.State{
			PRs: []pr.PR{{Repo: "org/repo", Number: 1}},
		},
	}

	if strings.Contains(m.renderFooter(), "approve workflows") {
		t.Fatal("footer offers approval on a PR with nothing awaiting it")
	}

	if _, cmd := m.doApproveWorkflows(); cmd != nil {
		t.Fatal("expected no approve command on a PR with nothing awaiting approval")
	}

	m.PRs[0].AwaitingApprovalRuns = 1

	if !strings.Contains(m.renderFooter(), "approve workflows") {
		t.Fatal("footer does not offer approval on a PR awaiting it")
	}

	if _, cmd := m.doApproveWorkflows(); cmd == nil {
		t.Fatal("expected an approve command")
	}
}

func TestAutoCmdsUsesPersistedAutoRerunCooldown(t *testing.T) {
	m := model{
		State: &engine.State{
			Config: config.Config{AutoCooldown: time.Hour},
			PRs: []pr.PR{{
				Repo:                    "org/repo",
				Number:                  1,
				CIStatus:                pr.CIFailed,
				FailedWorkflowRunsKnown: true,
				FailedWorkflowRuns:      1,
			}},
			AutoRerun:     map[string]bool{"org/repo#1": true},
			RerunFailed:   map[string]bool{},
			LastAutoCheck: map[string]time.Time{},
			LastAutoRerun: map[string]time.Time{"org/repo#1": time.Now()},
		},
	}

	if works := m.AutoWorks(); len(works) != 0 {
		t.Fatalf("expected cooldown to suppress autorerun, got %d works", len(works))
	}
}

func TestToggleAutoMergeChecksImmediatelyWhenReady(t *testing.T) {
	key := "org/repo#1"
	m := testAutoToggleModel(t, pr.PR{
		Repo:          "org/repo",
		Number:        1,
		OverallStatus: pr.StatusReady,
	})

	updated, _ := m.toggleAuto(engine.Automerge)
	got := updated.(model)

	if !got.AutoMerge[key] {
		t.Fatal("automerge was not enabled")
	}

	if got.LastAutoCheck["merge:"+key].IsZero() {
		t.Fatal("expected automerge to check immediately")
	}
}

func TestToggleAutoRerunChecksImmediatelyWhenEligible(t *testing.T) {
	key := "org/repo#1"
	m := testAutoToggleModel(t, pr.PR{
		Repo:                    "org/repo",
		Number:                  1,
		CIStatus:                pr.CIFailed,
		FailedWorkflowRunsKnown: true,
		FailedWorkflowRuns:      1,
	})

	updated, _ := m.toggleAuto(engine.Autorerun)
	got := updated.(model)

	if !got.AutoRerun[key] {
		t.Fatal("autorerun was not enabled")
	}

	if got.LastAutoCheck["rerun:"+key].IsZero() {
		t.Fatal("expected autorerun to check immediately")
	}
}

func TestToggleAutoRerunRespectsPersistedCooldown(t *testing.T) {
	key := "org/repo#1"
	m := testAutoToggleModel(t, pr.PR{
		Repo:                    "org/repo",
		Number:                  1,
		CIStatus:                pr.CIFailed,
		FailedWorkflowRunsKnown: true,
		FailedWorkflowRuns:      1,
	})
	m.LastAutoRerun[key] = time.Now()

	updated, _ := m.toggleAuto(engine.Autorerun)
	got := updated.(model)

	if !got.AutoRerun[key] {
		t.Fatal("autorerun was not enabled")
	}

	if !got.LastAutoCheck["rerun:"+key].IsZero() {
		t.Fatal("autorerun should not check immediately while persisted cooldown is active")
	}
}

func TestToggleAutoDisableClearsCheckCooldown(t *testing.T) {
	key := "org/repo#1"
	m := testAutoToggleModel(t, pr.PR{
		Repo:   "org/repo",
		Number: 1,
	})
	m.AutoRerun[key] = true
	m.LastAutoCheck["rerun:"+key] = time.Now()

	updated, _ := m.toggleAuto(engine.Autorerun)
	got := updated.(model)

	if got.AutoRerun[key] {
		t.Fatal("autorerun was not disabled")
	}

	if !got.LastAutoCheck["rerun:"+key].IsZero() {
		t.Fatal("autorerun check cooldown was not cleared")
	}
}

func TestRenderActivePRShowsReviewThreads(t *testing.T) {
	m := model{
		State: &engine.State{},
		width: 120,
	}

	for _, tc := range []struct {
		name             string
		resolved, total  int
		want, wantAbsent string
	}{
		{name: "unresolved", resolved: 4, total: 5, want: "Comments ◯ 4/5"},
		{name: "all resolved", resolved: 5, total: 5, want: "Comments ✓ 5/5"},
		{name: "no threads", wantAbsent: "Comments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := m.renderActivePR(pr.PR{
				Repo:                  "org/repo",
				Number:                1,
				ReviewThreads:         tc.total,
				ResolvedReviewThreads: tc.resolved,
			}, false)

			if tc.want != "" && !strings.Contains(out, tc.want) {
				t.Fatalf("expected %q in %q", tc.want, out)
			}

			if tc.wantAbsent != "" && strings.Contains(out, tc.wantAbsent) {
				t.Fatalf("did not expect %q in %q", tc.wantAbsent, out)
			}
		})
	}
}

func TestRenderActivePRShowsTakenOverAuthor(t *testing.T) {
	m := model{
		State: &engine.State{},
		width: 120,
	}

	out := m.renderActivePR(pr.PR{Repo: "org/repo", Number: 1, TakenOverFrom: "contributor"}, false)
	if !strings.Contains(out, "⇄ @contributor") {
		t.Fatalf("expected the original author in %q", out)
	}

	out = m.renderActivePR(pr.PR{Repo: "org/repo", Number: 1}, false)
	if strings.Contains(out, "⇄") {
		t.Fatalf("own PR should not show a takeover tag, got %q", out)
	}
}

func TestTruncateDisplayWidth(t *testing.T) {
	tests := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{name: "ascii", in: "abcdef", max: 4, want: "abc…"},
		{name: "wide", in: "界界abc", max: 5, want: "界界…"},
		{name: "fits", in: "界a", max: 3, want: "界a"},
		{name: "tiny", in: "abcdef", max: 1, want: "…"},
		{name: "zero", in: "abcdef", max: 0, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := truncateDisplayWidth(tt.in, tt.max); got != tt.want {
				t.Fatalf("expected %q, got %q", tt.want, got)
			}
		})
	}
}

func testAutoToggleModel(t *testing.T, p pr.PR) model {
	t.Helper()

	return model{
		State: &engine.State{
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
			MergeFailed:      map[string]bool{},
			RerunFailed:      map[string]bool{},
			LastAutoCheck:    map[string]time.Time{},
			RerunInFlight:    map[string]time.Time{},
			RerunInFlightSHA: map[string]string{},
		},
	}
}

func TestConditionKeysWorkBeforeAutomergeAndShowOnTheRow(t *testing.T) {
	p := pr.PR{Repo: "org/repo", Number: 1, Approvals: 1, ReviewThreads: 1}
	m := testAutoToggleModel(t, p)
	m.width = 120

	updated, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	updated, _ = updated.(model).handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("c")})
	m = updated.(model)

	if row := m.renderActivePR(p, false); !strings.Contains(row, "automerge off (2 approvals, any comments)") {
		t.Fatalf("expected the row to show the conditions set ahead of automerge, got %q", row)
	}

	if !strings.Contains(m.status, "automerge off (2 approvals, any comments)") {
		t.Fatalf("expected the status to say automerge is off, got %q", m.status)
	}

	// Pressed again, automerge waits for the comments, which is the default
	// and so not named on the row.
	updated, _ = m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("c")})
	m = updated.(model)

	if row := m.renderActivePR(p, false); !strings.Contains(row, "automerge off (2 approvals)") {
		t.Fatalf("expected the row to show the approvals condition only, got %q", row)
	}

	m.AutoMerge["org/repo#1"] = true

	if row := m.renderActivePR(
		p,
		false,
	); !strings.Contains(
		row,
		"automerge waits: 1 more approval, 1 unresolved comment",
	) {
		t.Fatalf("expected the row to say what automerge waits for, got %q", row)
	}

	p.Approvals, p.ResolvedReviewThreads = 2, 1

	if row := m.renderActivePR(p, false); !strings.Contains(row, "automerge (2 approvals)") {
		t.Fatalf("expected the row to show the conditions once they are met, got %q", row)
	}

	updated, _ = m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
	if got := updated.(model); got.MinApprovals["org/repo#1"] != 0 {
		t.Fatalf("expected 1 to drop the approvals condition, got %d", got.MinApprovals["org/repo#1"])
	}
}

// d picks the next longer delay and D the next shorter, and neither goes
// around. With automerge on, a shorter delay can merge the PR at once, so no
// press may pass through a delay shorter than the one the owner is heading
// for. The row names a delay the owner picked for the PR, never the one the
// tool was started with.
func TestDelayKeysStepThroughTheChoices(t *testing.T) {
	p := pr.PR{Repo: "org/repo", Number: 1}
	m := testAutoToggleModel(t, p)
	m.width = 120
	m.Config.AutoMergeDelay = 5 * time.Minute

	if row := m.renderActivePR(p, false); strings.Contains(row, "delay") {
		t.Fatalf("expected no word about the delay the tool was started with, got %q", row)
	}

	for _, step := range []struct{ key, want string }{
		{"d", "automerge off (30m delay)"},
		{"d", "automerge off (60m delay)"},
		{"d", "automerge off (60m delay)"},
		{"D", "automerge off (30m delay)"},
		{"D", "automerge off"},
		{"D", "automerge off (no delay)"},
		{"D", "automerge off (no delay)"},
		{"d", "automerge off"},
	} {
		updated, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(step.key)})
		m = updated.(model)

		// With automerge off, the row has a word about it only for a PR with
		// a setting of its own.
		row := m.renderActivePR(p, false)
		own := strings.Contains(step.want, "delay")

		if !strings.Contains(m.status, step.want) || strings.Contains(row, step.want) != own ||
			strings.Contains(row, "delay") != own {
			t.Fatalf(
				"after %q expected %q in the status and on the row, got %q and %q",
				step.key,
				step.want,
				m.status,
				row,
			)
		}
	}

	if _, own := m.Delays["org/repo#1"]; own {
		t.Fatalf("expected no delay of its own once back at the 5 minutes of the tool, got %v", m.Delays)
	}

	// A review from a minute ago holds automerge back for the rest of the delay.
	p.LastReviewAt = time.Now().Add(-time.Minute)
	m.PRs[0] = p
	m.AutoMerge["org/repo#1"] = true

	if row := m.renderActivePR(p, false); !strings.Contains(row, "automerge waits: 4 more minutes") {
		t.Fatalf("expected the row to say how long automerge still waits, got %q", row)
	}

	// The status shows the new delay also while automerge waits.
	updated, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
	m = updated.(model)

	if want := "automerge waits: 29 more minutes (30m delay)"; !strings.Contains(m.status, want) {
		t.Fatalf("expected the status to show the new delay, got %q", m.status)
	}

	// A delay the tool was started with that is not one of the choices steps
	// to the nearest choice on either side.
	if longer, shorter := stepDelay(10*time.Minute, true), stepDelay(10*time.Minute, false); longer != 30*time.Minute ||
		shorter != 5*time.Minute {
		t.Fatalf("expected 30m and 5m around 10m, got %s and %s", longer, shorter)
	}
}

func TestFooterWrapsToTheTerminalWidth(t *testing.T) {
	m := model{State: &engine.State{PRs: []pr.PR{{Repo: "org/repo", Number: 1}}}, width: 60}

	footer := m.renderFooter()
	if !strings.Contains(footer, "quit") {
		t.Fatalf("expected the footer to keep every key, got %q", footer)
	}

	lines := strings.Split(footer, "\n")
	if len(lines) < 2 {
		t.Fatalf("expected the footer to wrap at 60 columns, got %q", footer)
	}

	for _, line := range lines {
		if width := lipgloss.Width(line); width > 60 {
			t.Fatalf("line is %d columns wide, wider than the terminal: %q", width, line)
		}
	}

	// The list gives up the lines the wrapped footer takes.
	prs := make([]pr.PR, 10)
	for i := range prs {
		prs[i] = pr.PR{Repo: "org/repo", Number: i + 1}
	}

	m.PRs = prs
	m.height = 24

	if lines := strings.Count(m.View(), "\n") + 1; lines > m.height {
		t.Fatalf("expected the view to fit %d lines, got %d", m.height, lines)
	}

	m.width = 400

	if strings.Contains(m.renderFooter(), "\n") {
		t.Fatal("expected one line on a terminal that is wide enough")
	}
}

func TestHeaderShowsTheRunningVersion(t *testing.T) {
	m := model{State: &engine.State{Config: config.Config{Version: "v1.2.3 (abc1234)"}}, width: 80}

	if !strings.Contains(m.renderHeader(), "v1.2.3 (abc1234)") {
		t.Fatalf("expected the header to show the version, got %q", m.renderHeader())
	}

	// On a narrow terminal the version gives way, and the header still fits.
	m.width = 30
	m.lastFetch = time.Now()

	header := m.renderHeader()
	if strings.Contains(header, "v1.2.3") || lipgloss.Width(header) > 30 {
		t.Fatalf("expected a header without the version within 30 columns, got %q (%d)", header, lipgloss.Width(header))
	}
}

func TestHelpViewExplainsKeysAndStatuses(t *testing.T) {
	m := model{State: &engine.State{PRs: []pr.PR{{Repo: "org/repo", Number: 1, Title: "a title"}}}, width: 100}

	if !strings.Contains(m.renderFooter(), "help") {
		t.Fatal("expected the footer to point at the help")
	}

	updated, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	m = updated.(model)

	view := m.View()
	for _, want := range []string{hint.Automerge, hint.Ready, "Rebase onto the base branch"} {
		if !strings.Contains(strings.Join(strings.Fields(view), " "), want) {
			t.Fatalf("expected the help to contain %q, got %q", want, view)
		}
	}

	if strings.Contains(view, "a title") {
		t.Fatal("expected the help to take the place of the list")
	}

	// On a normal terminal the help is longer than the screen. It fits, and
	// the list keys scroll it instead of closing it.
	m.width, m.height = 80, 24

	if lines := strings.Count(m.View(), "\n") + 1; lines > m.height {
		t.Fatalf("expected the help to fit %d lines, got %d", m.height, lines)
	}

	if !strings.Contains(m.View(), "Jump to the first") || !strings.Contains(m.renderFooter(), "scroll") {
		t.Fatalf("expected the top of the help and a scroll hint, got %q", m.View())
	}

	updated, _ = m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	m = updated.(model)

	if !m.help || !strings.Contains(m.View(), "autorebase queue") || strings.Contains(m.View(), "Jump to the first") {
		t.Fatalf("expected the end of the help after scrolling down, got %q", m.View())
	}

	// Any other key closes it without doing what it normally does.
	updated, _ = m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	m = updated.(model)

	if m.help || m.AutoMerge["org/repo#1"] {
		t.Fatal("expected the key to only close the help")
	}
}

func TestAgeTickKeepsItselfGoing(t *testing.T) {
	m := model{State: &engine.State{}}

	if _, cmd := m.Update(ageTickMsg{}); cmd == nil {
		t.Fatal("expected the tick to schedule the next one")
	}
}

func TestRowShowsNotesNextToTheCommentCount(t *testing.T) {
	m := model{State: &engine.State{}, width: 120}

	p := pr.PR{Repo: "org/repo", Number: 1, ReviewThreads: 2, ResolvedReviewThreads: 1, Notes: 1}
	if row := m.renderActivePR(p, false); !strings.Contains(row, "✓ 1/1") || !strings.Contains(row, "1 note") {
		t.Fatalf("expected a resolved count and one note, got %q", row)
	}

	p = pr.PR{Repo: "org/repo", Number: 1, ReviewThreads: 2, Notes: 2}
	if row := m.renderActivePR(p, false); !strings.Contains(row, "Comments") || !strings.Contains(row, "2 notes") ||
		strings.Contains(row, "0/0") {
		t.Fatalf("expected only the notes, got %q", row)
	}
}

func TestRowShowsTheRerunCount(t *testing.T) {
	m := model{State: &engine.State{AutoRerun: map[string]bool{}, Config: config.Config{AutoMaxRetries: 3}}, width: 120}
	p := pr.PR{Repo: "org/repo", Number: 1, CIStatus: pr.CIFailed, Reruns: 2}

	if row := m.renderActivePR(p, false); !strings.Contains(row, "2 re-runs") {
		t.Fatalf("expected the count next to CI, got %q", row)
	}

	m.AutoRerun["org/repo#1"] = true

	if row := m.renderActivePR(p, false); !strings.Contains(row, "re-run 2 of 3") {
		t.Fatalf("expected the count against the limit, got %q", row)
	}

	p.Reruns = 0

	if row := m.renderActivePR(p, false); strings.Contains(row, "re-run") {
		t.Fatalf("expected nothing for a commit that was never re-run, got %q", row)
	}
}

func TestRowShowsThatARerunWasStarted(t *testing.T) {
	p := pr.PR{Repo: "org/repo", Number: 1, HeadSHA: "aaa", CIStatus: pr.CIFailed}
	m := testAutoToggleModel(t, p)
	m.width = 120

	if strings.Contains(m.renderActivePR(p, false), "re-running") {
		t.Fatal("expected nothing before a re-run")
	}

	updated, _ := m.Update(engine.RerunResult{PR: p})
	m = updated.(model)

	if !strings.Contains(m.renderActivePR(p, false), "re-running…") {
		t.Fatalf("expected the row to say a re-run is on its way, got %q", m.renderActivePR(p, false))
	}

	// A new commit is not being re-run.
	p.HeadSHA = "bbb"

	if strings.Contains(m.renderActivePR(p, false), "re-running") {
		t.Fatal("expected nothing for a new commit")
	}
}

func TestHideTakesAPROutOfTheListUntilShown(t *testing.T) {
	m := testAutoToggleModel(t, pr.PR{Repo: "org/repo", Number: 1, Title: "old and blocked"})
	m.PRs = append(m.PRs, pr.PR{Repo: "org/repo", Number: 2})
	m.width = 100

	key := func(m model, k string) model {
		updated, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})

		return updated.(model)
	}

	m = key(m, "h")

	if items := m.displayItems(); len(items) != 1 || items[0].pr.Number != 2 {
		t.Fatalf("expected only #2 in the list, got %v", items)
	}

	if view := m.View(); !strings.Contains(view, "1 PR · 1 hidden") ||
		!strings.Contains(view, "1 hidden · H shows them") {
		t.Fatalf("expected the view to count the hidden PR and say how to show it, got %q", view)
	}

	m = key(m, "H")

	items := m.displayItems()
	if len(items) != 2 || items[1].pr.Number != 1 {
		t.Fatalf("expected the hidden PR below the list, got %v", items)
	}

	if row := m.renderItem(items[1], false); !strings.Contains(row, "hidden") {
		t.Fatalf("expected the row to be marked as hidden, got %q", row)
	}

	// On the hidden row, the same key puts it back.
	m.cursor = 1
	m = key(m, "h")

	if _, hidden := m.Shown(); len(hidden) != 0 || len(m.displayItems()) != 2 {
		t.Fatalf("expected the PR back in the list, got hidden %v", hidden)
	}
}

func TestViewWithEveryPRHiddenSaysSoAndKeepsOneError(t *testing.T) {
	m := testAutoToggleModel(t, pr.PR{Repo: "org/repo", Number: 1})
	m.Hidden["org/repo#1"] = true
	m.width, m.height = 100, 40

	if view := m.View(); !strings.Contains(view, "Every open PR is hidden.") ||
		strings.Contains(view, "No open PRs found.") {
		t.Fatalf("expected the view to say that every PR is hidden, got %q", view)
	}

	// A refresh and a failed fetch must not look like nothing was ever loaded.
	m.loading = true
	m.err = errors.New("boom")

	view := m.View()
	if strings.Contains(view, "Loading PRs") || strings.Count(view, "boom") != 1 {
		t.Fatalf("expected no loading screen and the error once, got %q", view)
	}
}

func TestPausePersistsTogglesAndShowsState(t *testing.T) {
	dir := t.TempDir()
	if err := store.Save(dir, store.DB{Paused: true}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	var calls []bool

	cfg := config.Config{DataDir: dir, PollInterval: 2 * time.Minute}
	m := NewModel(cfg, fakeClient{}, nil, func() {}, func(paused bool) {
		calls = append(calls, paused)
	}).(model)
	m.width, m.height = 120, 40

	if m.loading {
		t.Fatal("expected loading to be false when starting paused")
	}

	if len(calls) != 1 || !calls[0] {
		t.Fatalf("expected NewModel to apply persisted paused=true, got %v", calls)
	}

	view := m.View()
	if !strings.Contains(view, "Background refresh is paused. Press R to refresh or p to resume.") {
		t.Fatalf("expected paused empty state, got %q", view)
	}

	if !strings.Contains(m.renderHeader(), "⏸ paused") {
		t.Fatalf("expected paused indicator in header, got %q", m.renderHeader())
	}

	footer := m.renderFooter()
	if !strings.Contains(footer, "p resume") || strings.Index(footer, "p resume") > strings.Index(footer, "R refresh") {
		t.Fatalf("expected p resume to the left of R refresh, got %q", footer)
	}

	// A failed manual refresh before the first successful fetch still shows the error.
	updated, _ := m.Update(resultsMsg{err: errors.New("offline")})
	m = updated.(model)

	if view = m.View(); !strings.Contains(view, "Error: offline") {
		t.Fatalf("expected fetch error while paused before first fetch, got %q", view)
	}

	// After a manual fetch succeeds with 0 PRs while paused, show "No open PRs found."
	updated, _ = m.Update(resultsMsg{prs: nil})
	m = updated.(model)

	if view = m.View(); !strings.Contains(view, "No open PRs found.") {
		t.Fatalf("expected empty PR list message after fetch, got %q", view)
	}

	// Pressing p resumes and marks loading=true.
	updated, _ = m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	m = updated.(model)

	if m.Paused || !m.loading {
		t.Fatalf("expected resumed state with loading=true, got paused=%v loading=%v", m.Paused, m.loading)
	}

	if len(calls) != 2 || calls[1] {
		t.Fatalf("expected setPaused(false) on resume, got %v", calls)
	}

	if footer = m.renderFooter(); !strings.Contains(footer, "p pause") {
		t.Fatalf("expected p pause in footer when resumed, got %q", footer)
	}

	reloaded, err := store.Load(dir)
	if err != nil || reloaded.Paused {
		t.Fatalf("expected paused=false persisted in db.yaml, got %v, err %v", reloaded.Paused, err)
	}
}
