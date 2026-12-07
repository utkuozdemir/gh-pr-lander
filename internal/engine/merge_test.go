package engine

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/utkuozdemir/gh-pr-lander/internal/github"
	"github.com/utkuozdemir/gh-pr-lander/internal/pr"
)

// A merge GitHub refused is not asked for again on the same commit. A new head
// commit (a rebase) gets a new try.
func TestRefusedAutomergeWaitsForNewHeadCommit(t *testing.T) {
	p := pr.PR{
		Repo: "org/repo", Number: 1, BaseBranch: "main", HeadSHA: "aaa", OverallStatus: pr.StatusReady,
	}
	key := p.RepoShort()

	m := testState(t, p)
	m.Client = fakeClient{mergeErr: fmt.Errorf("%w: required status check is expected", github.ErrMergeRefused)}
	m.AutoMerge[key] = true

	cmd := m.autoMergeWork(p)
	if cmd == nil {
		t.Fatal("expected automerge to merge a ready PR")
	}

	res, ok := cmd().(MergeResult)
	if !ok || !res.Auto || res.Err == nil {
		t.Fatalf("expected a failed automerge result, got %#v", res)
	}

	m.MergeDone(res)

	if m.autoMergeWork(p) != nil {
		t.Fatal("expected no second merge attempt on the refused commit")
	}

	rebased := p
	rebased.HeadSHA = "bbb"
	m.PrevPRs = []pr.PR{p}
	m.PRs = []pr.PR{rebased}
	m.checkTransitions()

	if m.autoMergeWork(rebased) == nil {
		t.Fatal("expected automerge to try again on the new head commit")
	}
}

// The PR list is as old as the last fetch. What reviewers did since then must
// hold automerge back, so it asks GitHub again right before the merge and
// applies its conditions to the answer.
func TestAutomergeAsksForReviewsAndCommentsAgainRightBeforeMerging(t *testing.T) {
	p := pr.PR{
		Repo: "org/repo", Number: 1, BaseBranch: "main", HeadSHA: "aaa", OverallStatus: pr.StatusReady,
		Approvals: 2, LastReviewAt: time.Now().Add(-time.Hour),
	}
	key := p.RepoShort()

	for name, test := range map[string]struct {
		since func(*pr.PR) // what happened on GitHub since the last fetch
		want  string
	}{
		"a comment":            {func(p *pr.PR) { p.ReviewThreads = 1 }, "automerge waits for 1 unresolved comment"},
		"a review":             {func(p *pr.PR) { p.LastReviewAt = time.Now() }, "automerge waits for 5 more minutes"},
		"a withdrawn approval": {func(p *pr.PR) { p.Approvals = 1 }, "automerge waits for 1 more approval"},
	} {
		t.Run(name, func(t *testing.T) {
			m := testState(t, p)
			m.Config.AutoMergeDelay = 5 * time.Minute
			m.AutoMerge[key] = true
			m.MinApprovals[key] = 2
			// A merge that would be refused, to tell apart whether it was tried.
			m.Client = fakeClient{mergeErr: github.ErrMergeRefused, refresh: func(p pr.PR) (pr.PR, error) {
				test.since(&p)

				return p, nil
			}}

			work := m.autoMergeWork(p)
			if work == nil {
				t.Fatal("expected automerge to start on a PR the last fetch showed as passing")
			}

			res, _ := work().(MergeResult)
			if !errors.Is(res.Err, ErrHeldBack) || res.Err.Error() != test.want {
				t.Fatalf("expected the merge to be held back with %q, got %v", test.want, res.Err)
			}

			m.MergeDone(res)

			// It is not a give-up. The cooldown stays, so a fetch that still
			// shows the old state does not start the same merge again.
			if m.IsMergeFailed(key) || m.autoMergeWork(p) != nil {
				t.Fatal("expected automerge to stay on and not to try again at once")
			}

			// A merge the owner starts does not ask, like it ignores every condition.
			if res, _ := m.MergeWork(p, false)().(MergeResult); !errors.Is(res.Err, github.ErrMergeRefused) {
				t.Fatalf("expected the owner's merge to go to GitHub, got %v", res.Err)
			}
		})
	}
}

// A lookup that fails is no answer, so nothing is merged. It says nothing
// about the commit, so automerge does not give up either.
func TestAutomergeDoesNotMergeWhenTheLookupFails(t *testing.T) {
	p := pr.PR{
		Repo: "org/repo", Number: 1, BaseBranch: "main", HeadSHA: "aaa", OverallStatus: pr.StatusReady,
	}

	m := testState(t, p)
	m.AutoMerge[p.RepoShort()] = true
	m.Client = fakeClient{mergeErr: github.ErrMergeRefused, refresh: func(p pr.PR) (pr.PR, error) {
		return p, errors.New("HTTP 502")
	}}

	res, _ := m.MergeWork(p, true)().(MergeResult)
	if res.Err == nil || errors.Is(res.Err, github.ErrMergeRefused) {
		t.Fatalf("expected the failed lookup to stop the merge, got %v", res.Err)
	}

	m.MergeDone(res)

	if m.IsMergeFailed(p.RepoShort()) {
		t.Fatal("expected automerge to stay on after a failed lookup")
	}
}

func TestManualMergeNeedsReadyPR(t *testing.T) {
	p := pr.PR{Repo: "org/repo", Number: 1, BaseBranch: "main", HeadSHA: "aaa", OverallStatus: pr.StatusStale}
	m := testState(t, p)

	if err := m.CheckMerge(p); err == nil {
		t.Fatal("expected no merge of a PR that is not ready")
	}
}

// Only a refusal is about the commit. Losing the race to another merge shows
// the PR as behind on the next fetch, and a network or server error is retried,
// so automerge does not give up on either.
func TestAutomergeGivesUpOnlyOnRefusal(t *testing.T) {
	p := pr.PR{
		Repo: "org/repo", Number: 1, BaseBranch: "main", HeadSHA: "aaa", OverallStatus: pr.StatusReady,
	}

	m := testState(t, p)
	m.AutoMerge[p.RepoShort()] = true

	for _, err := range []error{github.ErrNotFastForward, errors.New("fast-forward merge HTTP 502: bad gateway")} {
		m.MergeDone(MergeResult{PR: p, Auto: true, Err: err})

		if m.IsMergeFailed(p.RepoShort()) {
			t.Fatalf("expected automerge to stay on after %q", err)
		}
	}
}
