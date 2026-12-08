# gh-pr-lander

Watching one person's open pull requests and getting them merged with as little attention as possible, in a workflow where every commit is signed and merges are fast-forward only.

## Language

**Fast-forward merge**:
Merging a pull request by moving its base branch to the pull request's head commit, so no new commit is created and signatures stay intact.
_Avoid_: `/m`, merge comment, merge button

**Ready**:
A pull request that is approved, has every required check passing and is up to date with its base branch, so a fast-forward merge would be accepted. A check that is not required may still be running.
_Avoid_: mergeable, green

**Automerge**:
A standing request on one pull request to fast-forward merge it as soon as it becomes ready.
_Avoid_: merge when ready, auto-merge (GitHub's own feature of that name is a different thing)

**Approval**:
A person with write access to the repository whose latest review of the pull request approves it. Each person counts once.
_Avoid_: review, LGTM, approving review

**Unresolved comment**:
A review comment thread that nobody has marked as resolved, whether or not the code under it has changed since. A note is not one.
_Avoid_: open thread, outdated comment

**Note**:
A review comment thread the owner started on their own pull request that nobody else has replied to. It tells reviewers something and asks for nothing, so it never holds back automerge. Once someone else replies, it is an unresolved comment.
_Avoid_: informative comment, self comment

**Automerge condition**:
An extra requirement the owner sets on one pull request's automerge, on top of ready: a minimum number of approvals, or no unresolved comments. It is set before automerge is turned on and stays with the pull request. It holds back automerge only, never a merge the owner starts.
_Avoid_: merge rule, gate

**Re-run**:
Running the failed jobs of a commit's checks again. The re-run count of a pull request is how often that happened for its latest commit, whoever started it, and starts over with a new commit.
_Avoid_: retry, rerun attempt

**Hidden**:
A pull request the owner chose not to look at, such as an old one blocked on something. It leaves the list and stops notifying, and nothing else about it changes: it is still watched, and its automerge and re-runs go on. It stays hidden until the owner un-hides it or it is merged or closed.
_Avoid_: ignored, muted, archived, snoozed

**Paused**:
An instance-wide mode that stops periodic background refreshes from GitHub while leaving manual refreshes, post-action refreshes, and per-pull-request automation unchanged.
_Avoid_: offline, disabled, suspended

**Terminal app**:
The tool as run on the owner's own machine, where signing is possible. It works on its own, with no server.

**Server**:
An always-on instance of the tool with no terminal, which can do everything that needs no signing.

**Page**:
The server's web view of the owner's pull requests, used from a phone or a browser.

**Remote merge request**:
Asking for automerge on a pull request through the page, from a device that does not run the terminal app. It leaves no trace on the pull request.
