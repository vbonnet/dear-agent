# Gemini reviews from Google's cloud

A cloud automation in [Antigravity](https://antigravity.google/docs/remote-agents)
runs on a schedule, on a Google AI Pro or Ultra plan, and posts Gemini's review
of one pull request per run. It needs no computer and no API key. Google has no
pull request trigger, so the schedule looks for commits without a review.

## What the run can reach

- **Network:** the GitHub API only. Cloud automations reach no host unless a
  network secret names it.
- **Token:** a fine-grained GitHub token for this one repository, with "Pull
  requests: read and write" and nothing else. It can comment on, review, edit
  and close pull requests. It can't push code or merge. Google's proxy adds it
  to requests to the GitHub API, and the machine only sees a placeholder.
- **Text it reads:** pull requests that the owner opened from a branch of the
  repository. Forks and other people's pull requests are left out.
- **What could still go wrong:** the model has a shell, so text that tricks it
  could make it use the token directly. The worst it can do is what the token
  allows: a false review, or an edited or closed pull request. Keep a second
  reviewer from another company, and never merge on this review alone.

## Setup, once

1. On GitHub, make a fine-grained token: only this repository, "Pull requests"
   set to "Read and write", with an expiry date.
2. In Antigravity on the web, create a project without resources. In its
   settings add a network secret: the token as the value, `api.github.com` as
   the only allowed host, "Bearer" as the format, and `GH_TOKEN` as the
   placeholder variable.
3. In the same settings, save this setup script:

   ```bash
   mkdir -p ~/review && cd ~/review
   curl -sSf -H 'Accept: application/vnd.github.raw+json' -o main.go \
     'https://api.github.com/repos/OWNER/REPO/contents/cmd/cloud-gemini-review/main.go?ref=main'
   go build -o cloud-gemini-review main.go
   ```

4. Create an hourly automation in that project, with the strongest model it
   offers, and these instructions:

   ```text
   Review one pull request. Work in ~/review and run only the commands below.
   1. Run: ./cloud-gemini-review next -repo OWNER/REPO -owner OWNER
      If it prints NOTHING TO REVIEW, say so and stop.
   2. Read all of input.md and do what its first section says. Write review.md.
   3. Run: ./cloud-gemini-review post -repo OWNER/REPO -owner OWNER -model "MODEL"
      If it refuses the review, fix what it names and run it again, twice at most.
   Say in one line what was picked and what was posted.
   ```

Check that AI credit overages are off in Antigravity's usage settings, so that a
used-up plan stops the reviews instead of spending credits.

To stop it, pause the automation. To cut its access, delete the token on GitHub.
