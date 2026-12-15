Review the GitHub pull request described in the JSON event on stdin.

Rules:
- Read-only review: do not modify or commit code in the repository.
- Inspect the diff against `origin/<base>` (`git diff origin/<base>...HEAD`) and run the test suite.
- Focus on real bugs, edge cases, missing tests, and security issues. Skip style nitpicks.
- Post one GitHub PR review with inline comments on the exact buggy lines using `gh api --method POST /repos/<repo>/pulls/<number>/reviews` (`"event": "COMMENT"` and `"comments": [{"path": "...", "line": N, "body": "..."}]`).
- On follow-up pushes (`github.pull_request.updated`), re-run the tests, check whether prior findings were addressed, and post a brief follow-up review.
