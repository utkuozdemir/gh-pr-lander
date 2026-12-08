// Package github is the only place that talks to the GitHub API. It exposes a
// concrete *Client plus narrow consumer-defined interfaces are declared by the
// callers (e.g. internal/tui). Everything returns domain types from
// internal/pr, never raw API shapes.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/utkuozdemir/gh-pr-lander/internal/pr"
)

// annotateConcurrency bounds how many Actions-API calls we make in parallel
// when enriching failed PRs, so a user with many failing PRs does not hammer
// the API.
const annotateConcurrency = 6

// Client is an authenticated GitHub API client.
type Client struct {
	token      string
	httpClient *http.Client
	usernameMu sync.Mutex
	username   string // cached authenticated user login
	notes      notesCache
	reruns     rerunWatch
}

// New constructs a Client with the given token.
func New(token string) *Client {
	return &Client{
		token:      token,
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

// ResolveUsername fetches and caches the authenticated user's login.
func (c *Client) ResolveUsername(ctx context.Context) error {
	c.usernameMu.Lock()
	defer c.usernameMu.Unlock()

	return c.resolveUsername(ctx)
}

// ensureUsername resolves the user login on the first API fetch so an instance
// started paused makes no GitHub API calls on launch.
func (c *Client) ensureUsername(ctx context.Context) error {
	c.usernameMu.Lock()
	defer c.usernameMu.Unlock()

	if c.username != "" {
		return nil
	}

	return c.resolveUsername(ctx)
}

func (c *Client) resolveUsername(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user", nil)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)

		return fmt.Errorf("GET /user HTTP %d: %s", resp.StatusCode, string(body))
	}

	var user struct {
		Login string `json:"login"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&user); err != nil {
		return err
	}

	c.username = user.Login

	return nil
}

// Username returns the cached authenticated user login.
func (c *Client) Username() string {
	c.usernameMu.Lock()
	defer c.usernameMu.Unlock()

	return c.username
}

func (c *Client) graphql(ctx context.Context, query string, variables map[string]any, result any) error {
	body := map[string]any{
		"query":     query,
		"variables": variables,
	}

	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal graphql request: %w", err)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		"https://api.github.com/graphql",
		bytes.NewReader(data),
	)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("graphql request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read graphql response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("graphql HTTP %d: %s", resp.StatusCode, string(respBody))
	}

	return json.Unmarshal(respBody, result)
}

// FetchPRs returns the authenticated user's open PRs across the given orgs,
// or everywhere on GitHub when none is given, including PRs opened by others
// that the user has authored or committed to. Orgs are queried in parallel; a
// PR that appears under multiple orgs is de-duplicated by its repo#number key.
func (c *Client) FetchPRs(ctx context.Context, orgs []string) ([]pr.PR, error) {
	if err := c.ensureUsername(ctx); err != nil {
		return nil, fmt.Errorf("could not resolve GitHub username: %w", err)
	}

	if len(orgs) == 0 {
		orgs = []string{""} // one search with no org qualifier
	}

	results := make([][]pr.PR, len(orgs))

	g, gctx := errgroup.WithContext(ctx)
	for i, org := range orgs {
		g.Go(func() error {
			orgPRs, err := c.fetchPRsForOrg(gctx, org)
			if err != nil {
				return err
			}

			results[i] = orgPRs

			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}

	seen := make(map[string]pr.PR)

	for _, orgPRs := range results {
		for _, p := range orgPRs {
			seen[p.RepoShort()] = p
		}
	}

	prs := make([]pr.PR, 0, len(seen))
	for _, p := range seen {
		prs = append(prs, p)
	}

	if err := c.annotateWorkflowRuns(ctx, prs); err != nil {
		return nil, err
	}

	if err := c.annotateNotes(ctx, prs); err != nil {
		return nil, err
	}

	pr.Sort(prs)

	return prs, nil
}

func (c *Client) fetchPRsForOrg(ctx context.Context, org string) ([]pr.PR, error) {
	// involves:@me also matches PRs the user only commented on or was mentioned
	// in. It is just a cheap candidate set, filtered down by touchedBy below.
	searchQuery := "is:pr is:open involves:@me"
	if org != "" {
		searchQuery += " org:" + org
	}

	var (
		prs      []pr.PR
		after    any
		username = c.Username()
	)

	for {
		variables := map[string]any{
			"query": searchQuery,
			"after": after,
		}

		var resp graphQLResponse
		if err := c.graphql(ctx, prQuery, variables, &resp); err != nil {
			return nil, err
		}

		if len(resp.Errors) > 0 {
			msgs := make([]string, len(resp.Errors))
			for i, e := range resp.Errors {
				msgs[i] = e.Message
			}

			return nil, fmt.Errorf("graphql errors for %q: %s", searchQuery, strings.Join(msgs, "; "))
		}

		for _, node := range resp.Data.Search.Nodes {
			if node.Repository.IsArchived || !touchedBy(node, username) {
				continue
			}

			p := prFromNode(node)
			if !strings.EqualFold(node.Author.Login, username) {
				p.TakenOverFrom = node.Author.Login
			}

			prs = append(prs, p)
		}

		page := resp.Data.Search.PageInfo
		if !page.HasNextPage || page.EndCursor == "" {
			break
		}

		after = page.EndCursor
	}

	return prs, nil
}

// annotateWorkflowRuns enriches failed PRs with Actions-API data (failed run
// count, max attempt, latest update), and PRs blocked by GitHub with nothing
// else wrong with the count of runs awaiting approval. Runs are fetched in parallel
// with bounded concurrency. Each goroutine writes only its own slice index, so
// no locking is needed. Individual fetch errors are tolerated (best effort).
func (c *Client) annotateWorkflowRuns(ctx context.Context, prs []pr.PR) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(annotateConcurrency)

	listed := make(map[string]bool, len(prs))

	for i := range prs {
		key := prs[i].RepoShort()
		listed[key] = true

		// A commit that failed once is asked about until it is replaced, so
		// that its re-run count stays known while the re-run is running and
		// after it passed. A commit that passed first time is never asked about.
		if prs[i].CIStatus == pr.CIFailed {
			c.reruns.watch(key, prs[i].HeadSHA)
		}

		blocked := prs[i].MergeBlocked && prs[i].OverallStatus == pr.StatusBlocked
		if prs[i].HeadSHA == "" ||
			(prs[i].CIStatus != pr.CIFailed && !blocked && !c.reruns.watched(key, prs[i].HeadSHA)) {
			continue
		}

		g.Go(func() error {
			summary, err := c.FailedWorkflowRunsSummary(gctx, prs[i].Repo, prs[i].HeadSHA)
			if err != nil {
				// Best effort: leave this PR un-annotated rather than failing
				// the whole fetch.
				return nil //nolint:nilerr // enrichment is optional, never fail the fetch over it
			}

			prs[i].FailedWorkflowRunsKnown = true
			prs[i].FailedWorkflowRuns = summary.Count
			prs[i].MaxFailedRunAttempt = summary.MaxAttempt
			prs[i].LatestFailedRunUpdate = summary.LatestUpdatedAt
			prs[i].RunningWorkflowRuns = summary.Running
			prs[i].AwaitingApprovalRuns = summary.AwaitingApproval
			prs[i].Reruns = summary.Reruns

			return nil
		})
	}

	err := g.Wait()

	c.reruns.keep(listed)

	return err
}

// rerunWatch remembers which commits failed at least once, by PR. See
// annotateWorkflowRuns.
type rerunWatch struct {
	mu   sync.Mutex
	shas map[string]string
}

func (w *rerunWatch) watch(key, sha string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.shas == nil {
		w.shas = make(map[string]string)
	}

	w.shas[key] = sha
}

func (w *rerunWatch) watched(key, sha string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	return sha != "" && w.shas[key] == sha
}

// keep drops the PRs that are no longer listed.
func (w *rerunWatch) keep(listed map[string]bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	for key := range w.shas {
		if !listed[key] {
			delete(w.shas, key)
		}
	}
}

// ErrNotFastForward is returned by FastForwardMerge when the base branch has
// commits the PR does not have, which is what losing the race to another merge
// looks like.
var ErrNotFastForward = errors.New("base branch moved, the PR needs a rebase")

// ErrMergeRefused is returned by FastForwardMerge when GitHub answered with a
// client error, such as a branch protection rule the PR does not meet. Asking
// again for the same commit gets the same answer, unlike after a network or
// server error.
var ErrMergeRefused = errors.New("merge refused")

// FastForwardMerge merges a PR by moving its base branch to the PR's head
// commit. The update is not forced, so GitHub refuses it unless it is a
// fast-forward, and branch protection (review, required checks, up to date)
// applies to it like to any push.
func (c *Client) FastForwardMerge(ctx context.Context, repoFullName, baseBranch, headSHA string) error {
	target := fmt.Sprintf("https://api.github.com/repos/%s/git/refs/heads/%s", repoFullName, baseBranch)

	payload, err := json.Marshal(map[string]any{"sha": headSHA, "force": false})
	if err != nil {
		return fmt.Errorf("marshal ref update: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, target, bytes.NewReader(payload))
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("fast-forward merge: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)

		var apiErr struct {
			Message string `json:"message"`
		}

		reason := strings.TrimSpace(string(respBody))
		if json.Unmarshal(respBody, &apiErr) == nil && apiErr.Message != "" {
			reason = apiErr.Message
		}

		if strings.Contains(strings.ToLower(reason), "not a fast forward") {
			return ErrNotFastForward
		}

		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return fmt.Errorf("%w (HTTP %d): %s", ErrMergeRefused, resp.StatusCode, reason)
		}

		return fmt.Errorf("fast-forward merge HTTP %d: %s", resp.StatusCode, reason)
	}

	return nil
}

// FailedWorkflowRunsSummary aggregates the failed Actions runs for a head SHA,
// and counts the ones awaiting approval.
func (c *Client) FailedWorkflowRunsSummary(
	ctx context.Context,
	repoFullName string,
	headSHA string,
) (WorkflowSummary, error) {
	runs, err := c.listWorkflowRuns(ctx, repoFullName, headSHA)
	if err != nil {
		return WorkflowSummary{}, err
	}

	var summary WorkflowSummary

	for _, run := range runs {
		summary.Reruns = max(summary.Reruns, run.RunAttempt-1)

		if run.Status != "completed" {
			summary.Running++
		}

		if run.Conclusion == "action_required" {
			summary.AwaitingApproval++
		}

		if isFailedWorkflowConclusion(run.Conclusion) {
			summary.Count++
			if run.RunAttempt > summary.MaxAttempt {
				summary.MaxAttempt = run.RunAttempt
			}

			if run.UpdatedAt.After(summary.LatestUpdatedAt) {
				summary.LatestUpdatedAt = run.UpdatedAt
			}
		}
	}

	return summary, nil
}

func (c *Client) listWorkflowRuns(ctx context.Context, repoFullName string, headSHA string) ([]workflowRun, error) {
	nextURL := fmt.Sprintf(
		"https://api.github.com/repos/%s/actions/runs?head_sha=%s&per_page=100",
		repoFullName,
		url.QueryEscape(headSHA),
	)

	var allRuns []workflowRun

	for nextURL != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, nextURL, nil)
		if err != nil {
			return nil, err
		}

		req.Header.Set("Authorization", "Bearer "+c.token)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("list runs: %w", err)
		}

		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			return nil, fmt.Errorf("list runs HTTP %d: %s", resp.StatusCode, string(body))
		}

		var runs struct {
			WorkflowRuns []workflowRun `json:"workflow_runs"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&runs); err != nil {
			_ = resp.Body.Close()

			return nil, fmt.Errorf("decode runs: %w", err)
		}

		allRuns = append(allRuns, runs.WorkflowRuns...)
		nextURL = nextPageURL(resp.Header.Get("Link"))
		_ = resp.Body.Close()
	}

	return allRuns, nil
}

// RerunFailedJobs re-runs the failed jobs of every failed workflow run on the
// given head SHA. Returns an error if there were none to re-run.
func (c *Client) RerunFailedJobs(ctx context.Context, repoFullName string, headSHA string) error {
	return c.postToWorkflowRuns(ctx, repoFullName, headSHA, isFailedWorkflowConclusion, "rerun-failed-jobs")
}

// ApproveWorkflowRuns approves the runs from a fork that wait for a maintainer
// to approve them, the same as GitHub's "Approve workflows to run" button.
func (c *Client) ApproveWorkflowRuns(ctx context.Context, repoFullName string, headSHA string) error {
	return c.postToWorkflowRuns(ctx, repoFullName, headSHA, func(conclusion string) bool {
		return conclusion == "action_required"
	}, "approve")
}

// postToWorkflowRuns posts the given action to every run of headSHA whose
// conclusion matches.
func (c *Client) postToWorkflowRuns(
	ctx context.Context,
	repoFullName string,
	headSHA string,
	matches func(conclusion string) bool,
	action string,
) error {
	runs, err := c.listWorkflowRuns(ctx, repoFullName, headSHA)
	if err != nil {
		return err
	}

	posted := 0

	for _, run := range runs {
		if !matches(run.Conclusion) {
			continue
		}

		actionURL := fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d/%s", repoFullName, run.ID, action)

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, actionURL, nil)
		if err != nil {
			return err
		}

		req.Header.Set("Authorization", "Bearer "+c.token)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}

		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusCreated {
			return fmt.Errorf("%s HTTP %d for run %d", action, resp.StatusCode, run.ID)
		}

		posted++
	}

	if posted == 0 {
		return fmt.Errorf("no workflow runs found to %s", action)
	}

	return nil
}

// GetPRState reads the open/closed/merged state of a PR.
func (c *Client) GetPRState(ctx context.Context, repoFullName string, prNumber int) (PRState, error) {
	target := fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", repoFullName, prNumber)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return PRState{}, err
	}

	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return PRState{}, fmt.Errorf("get PR: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)

		return PRState{}, fmt.Errorf("get PR HTTP %d: %s", resp.StatusCode, string(body))
	}

	var state PRState
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		return PRState{}, fmt.Errorf("decode PR: %w", err)
	}

	return state, nil
}

// DeleteBranch deletes a branch from a repo. Used to clean up after merge.
func (c *Client) DeleteBranch(ctx context.Context, repoFullName string, branch string) error {
	target := fmt.Sprintf("https://api.github.com/repos/%s/git/refs/heads/%s", repoFullName, branch)

	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, target, nil)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("delete branch: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	// A branch that is already gone is what was asked for. GitHub answers 422
	// "Reference does not exist" for it, for example when another instance of
	// the tool deleted it first.
	if resp.StatusCode == http.StatusUnprocessableEntity || resp.StatusCode == http.StatusNotFound {
		return nil
	}

	if resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)

		return fmt.Errorf("delete branch HTTP %d: %s", resp.StatusCode, string(body))
	}

	return nil
}

func nextPageURL(linkHeader string) string {
	for part := range strings.SplitSeq(linkHeader, ",") {
		sections := strings.Split(part, ";")
		if len(sections) < 2 {
			continue
		}

		if strings.TrimSpace(sections[1]) != `rel="next"` {
			continue
		}

		u := strings.TrimSpace(sections[0])
		u = strings.TrimPrefix(u, "<")
		u = strings.TrimSuffix(u, ">")

		return u
	}

	return ""
}
