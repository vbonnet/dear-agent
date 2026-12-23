---
name: hill-climb-judgment
description: Use when someone asks an agent to learn a judgment call they make again and again and that has a short list of possible answers, such as which PRs to send back or which escalations deserve a human. Turns their past decisions into scored cases, tunes a draft skill against them, and tests it on cases it never saw. Trigger on "learn how I decide this", "tune this skill against my past calls", or "hill climb on my judgment".
---

# Hill-climb a judgment

A skill written from memory records the rule its owner believes they follow.
Their past decisions show the rule they do follow. This workflow turns those
decisions into cases, improves a draft skill until it makes the same calls, and
checks the result on cases kept out of sight.

The case set decides what gets learned. A label that isn't the owner's judgment
teaches the wrong rule and still raises the score, so most of the care here goes
into the cases and little into the wording of the skill.

It lives in dear-agent because this repository owns the rule it protects: a
measured skill may recommend, and only policy decides what an agent may do alone.

**Everything but the finished skill stays private.** Evidence, decisions, drafts,
and scores live in a worktree of the research repository named by
[`.dear-agent.yml`](../../../.dear-agent.yml), never here.

## Workflow

1. **Frame the call with its owner.** Write the question in one sentence, the
   closed list of answers, and what each wrong answer costs relative to the
   others. The owner sets the costs. Merging a PR they would have sent back and
   sending back one they would have merged are rarely equally bad.

2. **Collect cases, uncommitted.** Git history would keep the answers readable
   after step 4 hides them.
   - `cases/<id>.md`: only what the owner could see when they decided.
   - `decisions.jsonl`: one `{"id", "group", "decision", "reason"}` per case.
     Related cases, such as PRs in one stack, share a `group`.

   Read each case file for leaks: a later comment, a final status, or a title
   edited afterwards gives the answer away. Dozens of cases are enough to tune
   on. The holdout needs about 30 to be evidence, which takes roughly 100 cases
   in all; with fewer, call the final result a sanity check.

3. **Keep only the owner's own calls.** Have the owner confirm each decision or
   drop it. An account name is not proof when agents act under a person's login.
   Also drop calls that were won by persistence or a deadline, that turned on
   facts missing from the case file, or that the owner would make differently
   today. Record every drop and its reason.

4. **Seal a holdout before tuning.** Pick it by hash, so nobody chooses:

   ```bash
   # prints "holdout" for about 3 in 10 groups
   case "$(printf '%s' "$group" | git hash-object --stdin | cut -c1)" in
     [0-4]) echo holdout ;; *) echo tuning ;;
   esac
   ```

   Move the holdout's case files and decisions out of the worktree to a place the
   owner picks, then commit the tuning set. Tune in a new session: the one that
   collected the cases has seen every answer.

5. **Draft the skill from the cases.** Walk the owner through about ten tuning
   cases, starting with pairs that look inconsistent, such as a small request
   accepted beside a large one refused. Ask what they knew that settled it. The
   reasons they never wrote down are the first version of the skill.

6. **Climb.** Each round:
   - Give an agent the step 1 question, answers, and costs, the skill, and one
     case file, in a fresh context in an empty directory with no tools and no
     network, so it can't look up what happened. Run each case three times and
     record the majority answer in `predictions.jsonl` as `{"id", "decision"}`.
   - Score with the command below. The script does the arithmetic, not the model.
   - Read the misses, make one change to the skill, and run the whole set again.
     Keep the change only if the total cost fell by more than it moves between
     two runs of the same version. Commit each kept version with its score.
   - When a miss looks like a bad label, ask the owner instead of writing a rule
     around it. A rule that names one person, PR, or date fits one case; leave
     it out.

   Stop after three rounds in a row without a kept change.

7. **Test once on the holdout.** Freeze the skill, then run the holdout three
   ways on the same model: with the skill, with everything except the skill, and
   with the one constant answer that cost least on the tuning cases. An opened
   holdout is spent: another round of tuning needs new cases.

8. **Report, and leave authority alone.** Give the owner the three costs, how
   many cases the skill fixed and how many it broke, the worst misses, and what
   was dropped in step 3. If the skill doesn't beat both other runs, say so and
   don't ship it; that is a valid outcome. If it does, it may *recommend*. It
   never widens what an agent may do alone: the human-only categories in
   [autonomous merge](../../../docs/policies/autonomous-merge.ai.md) stay
   human-only whatever the score.

Put the finished skill where [skill placement](../../../docs/skill-placement.md)
says it belongs.

## Score a round

Cost keys read `owner>agent`. An id without a prediction, an extra or repeated
id, or a pair without a cost is an error, so a crashed run can't pass for a good
one.

```bash
jq -n --slurpfile d decisions.jsonl --slurpfile p predictions.jsonl \
  --argjson cost '{"send-back>merge": 5, "merge>send-back": 1}' '
  def ids: map(.id) | sort;
  if ($d | ids) != ($p | ids) or ($d | ids) != ($d | ids | unique)
  then error("decisions and predictions must cover the same ids once each")
  else ($p | INDEX(.id)) as $by
  | [$d[] | {id, pair: "\(.decision)>\($by[.id].decision)",
             same: (.decision == $by[.id].decision)}]
  | map(. + {cost: (if .same then 0
                    else $cost[.pair] // error("no cost for \(.pair)") end)})
  | {cases: length, agreed: (map(select(.same)) | length),
     cost: (map(.cost) | add), misses: map(select(.same | not) | {id, pair, cost})}
  end'
```

## Verification

- Every decision used was confirmed by its owner, and the dropped cases are
  listed with reasons.
- The holdout was chosen by hash before the first draft and scored once, after
  the skill was frozen.
- The report shows the three holdout costs from the scoring command, and says
  "sanity check" when the holdout has fewer than 30 cases.
- In this repository, `git diff --name-only origin/main...HEAD` and
  `git log origin/main..HEAD` show no case, decision, or score.

## References

- [Harness hygiene](../../../docs/policies/harness-hygiene.ai.md): rerun the
  comparison in step 7 with new cases on each new frontier model, and retire a
  skill that no longer helps.
- Nate B Jones, "3 AI Skills For 2027" (YouTube, 2026-12-23): the idea. The text
  and scoring here were written for this repository.
