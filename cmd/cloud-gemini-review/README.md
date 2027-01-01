# Review pull requests with Gemini from Google's cloud

`cloud-gemini-review` lets Gemini review your pull requests when none of your
computers is on. A scheduled run in
[Antigravity](https://antigravity.google/docs/remote-agents) picks one pull
request, reviews it, and posts the result. The run uses your Google AI Pro or
Ultra plan, and needs no API key.

Antigravity has no pull request trigger. Each run looks for a commit that has no
Gemini review yet, and stops if there is none.

## What a run can reach

- **Network:** only the GitHub API. Antigravity blocks every host that no
  network secret names. Don't allow other hosts for the token, because a host
  that echoes requests would show it to the model.
- **GitHub:** only the pull requests of one repository. The token lets the run
  comment on, review, edit, and close them. It doesn't let the run push code or
  merge. The machine sees a placeholder, and Google's proxy adds the token to
  requests that go to the GitHub API.
- **Pull requests:** only those that you opened from a branch of the repository.
  The command leaves out forks and other authors.

**Caution:** the model has a shell, and it reads the text of your pull requests.
Text that tricks the model could make it use the token for anything that the
token allows, such as a false review or a closed pull request. Keep a second
reviewer from another company, and don't merge on this review alone.

## Before you begin

Create a fine-grained GitHub token:

1. Under **Repository access**, select only the repository to review.
2. Under **Permissions**, set **Pull requests** to **Read and write**.
3. For a private repository, also set **Contents** to **Read-only**.
4. Set an expiration date.

## Set up the scheduled run

1. In Antigravity on the web, create a project without resources.
2. In the project's settings, under **Network secrets**, click **Add secret**,
   and enter these values:

   | Field | Value |
   |---|---|
   | Name | `GitHub token` |
   | Secret value | Your GitHub token |
   | Allowed hosts | `api.github.com` |
   | Auth format | Bearer |
   | Placeholder env var | `GH_TOKEN` |

3. Create an automation in that project. Select **Every hour** and the strongest
   model in the list.
4. Enter these instructions. Replace `OWNER/REPO`, `OWNER`, and `MODEL`, where
   `MODEL` is the name that the list shows, such as `Gemini Pro`:

   ```text
   Review one pull request. Run only the commands below, and work in ~/review.
   1. Run this as one command:
      mkdir -p ~/review && cd ~/review &&
      curl -sSf -H "Authorization: Bearer $GH_TOKEN" \
        -H "Accept: application/vnd.github.raw+json" -o main.go \
        "https://api.github.com/repos/OWNER/REPO/contents/cmd/cloud-gemini-review/main.go?ref=main" &&
      go build -o cloud-gemini-review main.go &&
      ./cloud-gemini-review next -repo OWNER/REPO -owner OWNER
      If it prints NOTHING TO REVIEW or fails, say so and stop.
   2. Read all of input.md and do what its first section says. Write review.md.
   3. Run: ./cloud-gemini-review post -model "MODEL"
      If it refuses the review, fix what it names and run it again, twice at most.
   Say in one line what was picked and what was posted.
   ```

5. In Antigravity's usage settings, check that AI credit overages are off. A
   used-up plan then stops the reviews instead of spending credits.

To try the setup without posting, add `-dry-run` to the `post` command.

Don't move the download to the project's setup script. Antigravity sets the
placeholder variable only after that script has run, and GitHub refuses most
requests without a token from a shared cloud address.

## Stop the scheduled run

To stop the reviews, pause the automation. To remove the run's access to GitHub,
delete the token on GitHub.
