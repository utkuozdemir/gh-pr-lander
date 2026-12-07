package engine

import (
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/utkuozdemir/gh-pr-lander/internal/pr"
)

// Automerge conditions.
//
// A PR that is ready can be merged, but automerge waits for more. It waits
// until every review comment is resolved, unless the owner said that comments
// do not matter on this PR, and the owner can ask for a second or third
// approval. It also leaves a while after the newest review before it merges,
// so that a reviewer who approved can still add a comment. A condition is set
// per PR and stays with it until the PR is gone, whether automerge is on or
// off. That order matters: turning automerge on for a ready
// PR merges it at once, so the conditions have to be there first. A condition
// holds back automerge only. A merge the owner starts needs no more than
// GitHub does.

// MaxApprovals is the most approvals automerge can be told to wait for.
const MaxApprovals = 3

// DelayChoices are the delays after a review the owner can pick for one PR.
// Zero is no delay.
var DelayChoices = []time.Duration{0, 5 * time.Minute, 30 * time.Minute, time.Hour}

// conditions contains what automerge waits for on one PR. It is a copy of the
// state, so that a Work can check it.
type conditions struct {
	approvals   int
	anyComments bool
	delay       time.Duration
}

func (s *State) conditions(key string) conditions {
	return conditions{approvals: s.MinApprovals[key], anyComments: s.AnyComments[key], delay: s.MergeDelay(key)}
}

// AutomergeWaitsFor lists what the PR's automerge conditions still ask for,
// in words for the owner. It is empty when automerge has no condition left to
// wait for, which says nothing about the PR being ready.
func (s *State) AutomergeWaitsFor(p pr.PR) []string {
	return s.conditions(p.RepoShort()).waitsFor(p)
}

// AutomergeWaitsForReviewers reports whether automerge waits for an approval
// or a resolved comment. The delay does not count, it ends without anyone
// doing something.
func (s *State) AutomergeWaitsForReviewers(p pr.PR) bool {
	return len(s.conditions(p.RepoShort()).reviewers(p)) > 0
}

func (c conditions) reviewers(p pr.PR) []string {
	var waits []string

	if missing := c.approvals - p.Approvals; missing == 1 {
		waits = append(waits, "1 more approval")
	} else if missing > 1 {
		waits = append(waits, fmt.Sprintf("%d more approvals", missing))
	}

	if !c.anyComments {
		if open := p.UnresolvedThreads(); open == 1 {
			waits = append(waits, "1 unresolved comment")
		} else if open > 1 {
			waits = append(waits, fmt.Sprintf("%d unresolved comments", open))
		}
	}

	return waits
}

func (c conditions) waitsFor(p pr.PR) []string {
	waits := c.reviewers(p)

	// The delay counts from the review, which a rebase does not change. A
	// rebase makes the PR ready again, so counting from there would restart
	// the delay every time. Without a delay the review time is ignored: a
	// clock behind GitHub's puts a new review in the future.
	if left := c.delay - time.Since(p.LastReviewAt); c.delay > 0 && left > 0 {
		if minutes := int(math.Ceil(left.Minutes())); minutes == 1 {
			waits = append(waits, "1 more minute")
		} else {
			waits = append(waits, fmt.Sprintf("%d more minutes", minutes))
		}
	}

	return waits
}

// MergeDelay is how long the PR's automerge waits after the newest review:
// what the owner picked for this PR, else what the tool was started with.
func (s *State) MergeDelay(key string) time.Duration {
	if delay, ok := s.Delays[key]; ok {
		return delay
	}

	return s.Config.AutoMergeDelay
}

// SetMergeDelay gives the PR's automerge its own delay after a review. The
// delay the tool was started with means no choice of its own.
func (s *State) SetMergeDelay(p pr.PR, delay time.Duration) (Work, error) {
	key := p.RepoShort()

	if delay == s.Config.AutoMergeDelay {
		delete(s.Delays, key)
	} else {
		s.Delays[key] = delay
	}

	slog.Info("automerge delay set", "pr", key, "delay", delay)

	return s.conditionChanged(p)
}

// SetMinApprovals tells the PR's automerge how many approvals to wait for.
// One or less means no condition: whatever the repository requires. It
// returns the merge to start if the PR now passes.
func (s *State) SetMinApprovals(p pr.PR, approvals int) (Work, error) {
	key := p.RepoShort()

	if approvals <= 1 {
		delete(s.MinApprovals, key)
	} else {
		s.MinApprovals[key] = min(approvals, MaxApprovals)
	}

	slog.Info("automerge approvals set", "pr", key, "approvals", s.MinApprovals[key])

	return s.conditionChanged(p)
}

// ToggleAnyComments flips whether the PR's automerge goes ahead with review
// comments unresolved. Without it automerge waits until none is.
func (s *State) ToggleAnyComments(p pr.PR) (Work, error) {
	key := p.RepoShort()

	if s.AnyComments[key] {
		delete(s.AnyComments, key)
	} else {
		s.AnyComments[key] = true
	}

	slog.Info("automerge comments condition set", "pr", key, "any_comments", s.AnyComments[key])

	return s.conditionChanged(p)
}

func (s *State) conditionChanged(p pr.PR) (Work, error) {
	if err := s.SaveDB(); err != nil {
		slog.Error("failed to save db", "error", err)

		return nil, err
	}

	// Loosening a condition can make the PR pass right now.
	return s.autoMergeWork(p), nil
}
