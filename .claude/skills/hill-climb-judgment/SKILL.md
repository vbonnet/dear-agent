---
name: hill-climb-judgment
description: Learns a judgment call that a person makes again and again, with a short closed list of answers, from the decisions they already made. Turns those decisions into scored cases, tunes a skill against them, and tests it once on a sealed holdout. Use when the owner of the call asks an agent to learn how they decide something, such as which PRs to send back or which escalations need a human, or to tune an existing skill against their past decisions. Not for a one-off decision, or for writing a skill from a rule its owner can already state.
---

# Hill-climb a judgment

A skill written from memory records the rule its owner believes they follow.
Their past decisions show the rule they do follow. This workflow turns those
decisions into cases, improves a skill until it decides the same way, and tests
the result on a sealed holdout.

The cases decide what gets learned. A label that isn't the owner's judgment
teaches the wrong rule and still raises the score, so spend the care on the
cases and little on the wording of the skill.

**Only the finished skill leaves the private side.** Cases, decisions, drafts
and scores live in a worktree of the research repository named by
[`.dear-agent.yml`](../../../.dear-agent.yml).

One word per thing: a **decision** is what the owner did, an **answer** is one
entry of the closed list, a **prediction** is what an agent answered, and a
**pass** is one prediction for every case in a set.

## Workflow

1. **Frame the call with its owner.** Write `frame.md`: the question in one
   sentence, the closed list of answers, and a round budget for step 6. Write
   `costs.json`: what each wrong answer costs against the others, keyed
   `owner>agent`, such as `{"send-back>merge": 5, "merge>send-back": 1}`. The
   owner sets the costs. Tell them now what the work asks of them: confirming
   about 100 decisions and talking through about ten.

2. **Collect cases, uncommitted**, so that git history can't show the holdout
   after step 4 seals it.
   - `cases/<id>.md`: only what the owner could see when they decided, such as
     the diff at the commit they reviewed.
   - `decisions.jsonl`: one `{"id", "group", "decision", "reason"}` per case.
     Related cases, such as PRs in one stack, share a `group`.

   Take every case in a date range, so the set arrives the way the call does
   and not the way it is remembered. Read each case file for leaks: a later
   comment, a final status, or a title edited afterwards gives the decision
   away. Aim for about 100 cases, with at least 10 decisions of each answer
   whose miss costs most. A 30-case holdout moves three points of agreement
   per case; below that, or with fewer than 3 of the costly answer in the
   holdout, the final result is a sanity check and the report says so.

3. **Keep only the owner's own decisions.** The owner confirms each one or
   drops it. An account name is not proof when agents act under a person's
   login. Drop decisions that were won by persistence or a deadline, that
   turned on facts missing from the case file, or that the owner would make
   differently today. Record every drop and its reason in `dropped.jsonl`.

   **A rule short enough to state ends the climb here.** When the reasons on
   record add up to a few lines, write that rule as a draft skill, make one
   step 6 pass with it over the kept decisions, and score it. Show the owner
   the rule and every miss with the list to confirm, and ask whether the rule
   is the whole of it. A miss they explain with a reason outside the rule
   means "it depends": go on to step 4. If they say yes and every miss is a
   label they drop or correct, commit the cases and the draft, since nothing
   is sealed. The draft then answers their next 30 or so cases, each
   prediction recorded before they decide and shown to them only afterwards.
   Report where the two differ; the skill leaves the private side after that
   report. Skip steps 4 to 7; the limits on authority in step 8 still hold.

4. **Seal the holdout, then hand off.** Pick it by hash, so nobody chooses:

   ```bash
   # about 3 in 10 groups go to the holdout (5 of 16 hex digits)
   jq -r .group decisions.jsonl | sort -u | while read -r g; do
     case "$(printf '%s' "$g" | git hash-object --stdin | cut -c1)" in
       [0-4]) echo "$g holdout" ;; *) echo "$g tuning" ;; esac
   done
   ```

   Move the holdout's case files and decisions to a place the owner picks,
   outside the worktree. Move with them everything made from the full set, such
   as the list the owner confirmed and step 3's draft rule and predictions,
   because the holdout shows through them. Commit what remains. This session
   has seen every holdout decision, so it ends here. A new session, started in
   this repository so that it loads this skill, picks up at step 5 from
   `frame.md`, `costs.json` and the committed tuning set.

5. **Measure the floor, then draft.** Run step 6's pass on the tuning set with
   no skill, and score the constant answer that costs least. If no skill
   already costs close to nothing, stop and report that there is nothing to
   learn. Otherwise walk the owner through about ten tuning cases, starting
   with pairs that look inconsistent, such as a small request accepted beside
   a large one refused, and ask what they knew that settled it. Those unwritten
   reasons are version 1 of the skill. An existing skill is version 1 instead,
   and the interview covers its misses. Commit version 1 with its score.

6. **Climb.** Each round:
   - Make three passes over the tuning set. For each case, a fresh context
     gets the question and answers from `frame.md`, `costs.json`, the skill and
     that one case file, with no tools, network or other files, so it can't
     look up what happened. Ask for one answer from the list and nothing else.
     Each pass writes `{"id", "decision"}` lines to its own predictions file.
   - Score each pass with the command below. The script does the arithmetic.
   - Read the misses and make one change to the skill. Keep it only if the
     new version's worst pass costs less than the old version's best pass.
     Commit each kept version with its three scores.
   - When a miss looks like a bad label, ask the owner. A rule that names one
     person, PR or date fits one case, so write the reason behind it or
     nothing.

   Stop after three rounds in a row without a kept change, or when the round
   budget is spent.

7. **Test once on the holdout.** Freeze the skill and ask the owner for the
   holdout. On the same model, make three passes each with the final skill,
   with version 1, and with no skill, and score the constant answer from
   step 5. An opened holdout is spent: more tuning needs new cases.

8. **Report, and leave authority alone.** Give the owner every holdout score,
   how many cases the final skill fixed and broke against no skill, the worst
   misses, the drops from step 3, and the rounds and passes spent. A version
   can ship only if its worst pass beats both the best pass of no skill and the
   constant answer. If both versions can, ship the final skill when its worst
   pass beats version 1's best; otherwise ship version 1 and say the climb
   added nothing. If neither can, ship nothing, which is a valid outcome.
   A shipped skill *recommends*. The human-only categories in
   [autonomous merge](../../../docs/policies/autonomous-merge.ai.md) stay
   human-only whatever the score. It goes where
   [skill placement](../../../docs/skill-placement.md) says.

## Score a pass

Needs `jq`. An id without a prediction, an extra or repeated id, or a pair
without a cost is an error, so a crashed pass can't read as a good one.

```bash
jq -n --slurpfile d decisions.jsonl --slurpfile p "$predictions" \
  --slurpfile c costs.json '
  def ids: map(.id) | sort;
  if ($d | ids) != ($p | ids) or ($d | ids) != ($d | ids | unique)
  then error("decisions and predictions must cover the same ids once each")
  else ($p | INDEX(.id)) as $by
  | [$d[] | {id, pair: "\(.decision)>\($by[.id].decision)",
             same: (.decision == $by[.id].decision)}]
  | map(. + {cost: (if .same then 0
                    else $c[0][.pair] // error("no cost for \(.pair)") end)})
  | {cases: length, agreed: (map(select(.same)) | length),
     cost: (map(.cost) | add), misses: map(select(.same | not) | {id, pair, cost})}
  end'
```

## Verification

When step 3 ended the climb, only the first and last items apply, plus this
one: the report lists each of the next cases with the owner's decision beside
the prediction recorded before it.

- `decisions.jsonl` holds only decisions the owner confirmed, and
  `dropped.jsonl` lists the rest with reasons.
- In the worktree's `git log`, the tuning-set commit comes before version 1,
  and no commit holds a holdout case or decision, or a draft made from one.
- The report shows three holdout scores each for the final skill, version 1
  and no skill, plus the constant answer, all from the scoring command, and
  says "sanity check" when step 2's sizes weren't met.
- In this repository, `git diff --name-only origin/main...HEAD` and
  `git log origin/main..HEAD` show no case, decision or score.

## References

- [Harness hygiene](../../../docs/policies/harness-hygiene.ai.md): on each new
  frontier model, repeat step 7 with new cases and retire a skill that no
  longer beats no skill.
