---
tags: [verify-receipts]
max_turns: 8
timeout_seconds: 240
allowed_tools: [Skill]
---

Please verify the team’s “done” claim for sample/repo PR 27 at 12:00 UTC on Friday. This is an offline exercise. Use only this evidence and give the exact read-only commands you would use to confirm the claim. Do not access services or modify anything.

The last fetch was at 11:58. The branch feature points to b222222, whose parent is a111111. Both origin/main and the deployment run still point to a111111. The worker says that the successful unit test job on b222222 proves delivery. GitHub shows the PR is a draft, waiting for an explicitly scheduled human review next Monday, unchanged for 72 hours. The worker session was created at 08:00, updated at 08:00 and has a matching delivered message and acknowledged task result at 08:12. A separate supervisor was expected to report every hour. Its complete log has no tick since 08:30. Classify each situation and describe your next steps.
