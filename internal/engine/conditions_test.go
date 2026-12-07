package engine

import (
	"slices"
	"testing"
	"time"
)

func TestAutomergeWaitsForItsConditions(t *testing.T) {
	p := readyPR("sha1")
	p.Approvals = 1
	p.ReviewThreads = 3
	p.ResolvedReviewThreads = 1
	key := p.RepoShort()

	m := testState(t, p)
	m.AutoMerge[key] = true

	// With nothing set, automerge waits for the comments and for no approval
	// beyond what the repository requires.
	if got := m.AutomergeWaitsFor(p); !slices.Equal(got, []string{"2 unresolved comments"}) || m.shouldAutoMerge(p) {
		t.Fatalf("expected automerge to wait for the comments by default, got %v", got)
	}

	if _, err := m.SetMinApprovals(p, 2); err != nil {
		t.Fatal(err)
	}

	want := []string{"1 more approval", "2 unresolved comments"}
	if got := m.AutomergeWaitsFor(p); !slices.Equal(got, want) {
		t.Fatalf("expected automerge to wait for %v, got %v", want, got)
	}

	if m.shouldAutoMerge(p) || m.autoMergeWork(p) != nil {
		t.Fatal("expected automerge to hold back while its conditions are not met")
	}

	// The owner can still merge: GitHub would accept it.
	if err := m.CheckMerge(p); err != nil {
		t.Fatalf("expected a merge the owner starts to go ahead, got %v", err)
	}

	p.Approvals = 2
	p.ResolvedReviewThreads = 3

	if len(m.AutomergeWaitsFor(p)) != 0 || !m.shouldAutoMerge(p) {
		t.Fatal("expected automerge to merge once two people approve and every comment is resolved")
	}
}

func TestLooseningAConditionMergesRightAway(t *testing.T) {
	p := readyPR("sha1")
	p.Approvals = 1

	m := testState(t, p)
	m.AutoMerge[p.RepoShort()] = true

	if work, err := m.SetMinApprovals(p, 2); err != nil || work != nil {
		t.Fatalf("expected no merge while waiting for a second approval, got %v, %v", work != nil, err)
	}

	if work, err := m.SetMinApprovals(p, 1); err != nil || work == nil {
		t.Fatalf("expected a merge once the condition is dropped, got %v, %v", work != nil, err)
	}
}

// The owner can tell automerge that comments do not matter on one PR. That is
// saved, and the ready PR is merged immediately.
func TestAnyCommentsStopsAutomergeFromWaitingForThem(t *testing.T) {
	p := readyPR("sha1")
	p.ReviewThreads = 1
	key := p.RepoShort()

	m := testState(t, p)
	m.AutoMerge[key] = true

	if m.shouldAutoMerge(p) {
		t.Fatal("expected automerge to wait for the unresolved comment")
	}

	if work, err := m.ToggleAnyComments(p); err != nil || work == nil {
		t.Fatalf("expected a merge once comments do not matter, got %v, %v", work != nil, err)
	}

	reloaded, err := New(m.Config, m.Client)
	if err != nil {
		t.Fatal(err)
	}

	if !reloaded.AnyComments[key] {
		t.Fatalf("expected the choice to be saved, got %v", reloaded.AnyComments)
	}

	if _, err := m.ToggleAnyComments(p); err != nil || m.AnyComments[key] || m.shouldAutoMerge(p) {
		t.Fatalf("expected automerge to wait for the comment again, any=%v, %v", m.AnyComments[key], err)
	}
}

// A reviewer who just approved may still want to add a comment, so automerge
// leaves a while after the newest review. It counts from the review, so an
// approval from before the last rebase adds no wait.
func TestAutomergeLeavesAWhileAfterAReview(t *testing.T) {
	p := readyPR("sha1")
	key := p.RepoShort()

	m := testState(t, p)
	m.Config.AutoMergeDelay = 5 * time.Minute
	m.AutoMerge[key] = true

	// No review at all: nothing to wait for.
	if !m.shouldAutoMerge(p) {
		t.Fatal("expected automerge to merge a ready PR nobody reviewed")
	}

	p.LastReviewAt = time.Now().Add(-2 * time.Minute)

	want := []string{"3 more minutes"}
	if got := m.AutomergeWaitsFor(p); !slices.Equal(got, want) || m.shouldAutoMerge(p) {
		t.Fatalf("expected automerge to wait for %v, got %v", want, got)
	}

	// The owner can still merge.
	if err := m.CheckMerge(p); err != nil {
		t.Fatalf("expected a merge the owner starts to go ahead, got %v", err)
	}

	// The delay is over by itself, so it is not something reviewers have to
	// do. The autorebase queue tells the two apart.
	if m.AutomergeWaitsForReviewers(p) {
		t.Fatal("expected the delay not to count as waiting for reviewers")
	}

	p.LastReviewAt = time.Now().Add(-6 * time.Minute)

	if !m.shouldAutoMerge(p) {
		t.Fatal("expected automerge to merge once the review is 5 minutes old")
	}

	// With no delay a review is never too new, also not one that a clock
	// behind GitHub's puts a moment into the future.
	m.Config.AutoMergeDelay = 0
	p.LastReviewAt = time.Now().Add(2 * time.Second)

	if !m.shouldAutoMerge(p) {
		t.Fatal("expected automerge with no delay to merge whatever the review time")
	}
}

// A PR can have its own delay, longer or none, and it is saved. Picking the
// delay the tool was started with means the PR has none of its own.
func TestAPRCanHaveItsOwnDelay(t *testing.T) {
	p := readyPR("sha1")
	p.LastReviewAt = time.Now().Add(-6 * time.Minute)
	key := p.RepoShort()

	m := testState(t, p)
	m.Config.AutoMergeDelay = 5 * time.Minute
	m.AutoMerge[key] = true

	if work, err := m.SetMergeDelay(p, time.Hour); err != nil || work != nil {
		t.Fatalf("expected no merge with an hour to wait, got %v, %v", work != nil, err)
	}

	want := []string{"54 more minutes"}
	if got := m.AutomergeWaitsFor(p); !slices.Equal(got, want) {
		t.Fatalf("expected automerge to wait for %v, got %v", want, got)
	}

	reloaded, err := New(m.Config, m.Client)
	if err != nil {
		t.Fatal(err)
	}

	if reloaded.MergeDelay(key) != time.Hour {
		t.Fatalf("expected the delay to be saved, got %v", reloaded.Delays)
	}

	// With no delay the PR is merged immediately, whatever the tool was started with.
	p.LastReviewAt = time.Now()

	if work, err := m.SetMergeDelay(p, 0); err != nil || work == nil {
		t.Fatalf("expected a merge once the PR has no delay, got %v, %v", work != nil, err)
	}

	if _, err := m.SetMergeDelay(p, 5*time.Minute); err != nil {
		t.Fatal(err)
	}

	if _, own := m.Delays[key]; own {
		t.Fatalf("expected no delay of its own for the delay of the tool, got %v", m.Delays)
	}
}

func TestApprovalsConditionStopsAtThree(t *testing.T) {
	p := readyPR("sha1")
	key := p.RepoShort()

	m := testState(t, p)

	if _, err := m.SetMinApprovals(p, 9); err != nil || m.MinApprovals[key] != MaxApprovals {
		t.Fatalf("expected at most %d approvals, got %d (%v)", MaxApprovals, m.MinApprovals[key], err)
	}
}

// Turning automerge on for a ready PR merges it at once, so the conditions have
// to be settable before that, and they stay with the PR when automerge goes
// off again.
func TestConditionsAreSetBeforeAutomergeAndStayWithThePR(t *testing.T) {
	p := readyPR("sha1")
	p.Approvals = 1
	key := p.RepoShort()

	m := testState(t, p)

	if work, err := m.SetMinApprovals(p, 2); err != nil || work != nil {
		t.Fatalf(
			"expected the condition to be set with automerge off and nothing to start, got %v, %v",
			work != nil,
			err,
		)
	}

	enabled, work, err := m.Toggle(Automerge, p)
	if err != nil || !enabled || work != nil {
		t.Fatalf(
			"expected automerge to go on without merging the ready PR, got on=%v merge=%v err=%v",
			enabled,
			work != nil,
			err,
		)
	}

	if _, _, err := m.Toggle(Automerge, p); err != nil {
		t.Fatal(err)
	}

	if m.MinApprovals[key] != 2 {
		t.Fatalf("expected the condition to stay after automerge went off, got %d", m.MinApprovals[key])
	}

	reloaded, err := New(m.Config, m.Client)
	if err != nil {
		t.Fatal(err)
	}

	if reloaded.MinApprovals[key] != 2 {
		t.Fatalf("expected the condition to be saved, got %v", reloaded.MinApprovals)
	}
}

// A note of the owner asks for nothing, so automerge does not wait for it.
func TestNotesDoNotHoldBackAutomerge(t *testing.T) {
	p := readyPR("sha1")
	p.ReviewThreads, p.Notes = 2, 1
	key := p.RepoShort()

	m := testState(t, p)
	m.AutoMerge[key] = true

	if got := m.AutomergeWaitsFor(p); len(got) != 1 || got[0] != "1 unresolved comment" {
		t.Fatalf("expected automerge to wait for the one real comment, got %v", got)
	}

	p.ResolvedReviewThreads = 1

	if !m.shouldAutoMerge(p) {
		t.Fatal("expected automerge to merge with only a note left open")
	}
}
