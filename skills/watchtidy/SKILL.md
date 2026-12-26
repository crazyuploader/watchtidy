---
name: watchtidy
description: Find wrong entries in a watch history on Trakt, SIMKL or MDBList with the watchtidy command. Use when somebody says that shows are marked as watched that they never saw, that a sync or an import filled their history, or that their services disagree.
---

# Check a watch history with watchtidy

`watchtidy check` and `watchtidy plan` only read your services, so they're safe to run. `apply` and `undo`
change real accounts.

1. Ask which service the user trusts most and pass it as `--primary`. Don't guess, because everything else is compared
   against it.
2. Run `watchtidy check -o json > report.json`. Trakt and SIMKL each print a URL and a code on stderr. Pass both on to
   the user and wait for them to approve. Never ask for a password.
3. Start with `services[].suspect`, then look at `bulk_marks`, `extra`, `missing` and `unmatched`.
4. Run `watchtidy plan --from report.json`. It writes `watchtidy-plan.yaml`, with one group for each bulk mark.
5. Go through the groups with the user. Only they know what they watched. Set `do` to `remove` or `copy` when they tell
   you to, and leave it at `nothing` when they aren't sure.

6. Run `watchtidy apply --dry-run` and show the user the result, including the warnings.
7. Let the user run `watchtidy apply` and type the confirmation. Don't use `--yes` unless they ask you to. Tell them the
   name of the undo file.

"Suspect" doesn't mean wrong. Episodes imported from another site have bulk dates too. If the user did watch them, the
primary service is the one that's incomplete, and `copy` is the right choice.

The report and the plan are the user's private viewing history. Don't send them anywhere, and delete the report when
you're finished. Pass the
MDBList key through `WATCHTIDY_MDBLIST_API_KEY`. Don't print it or put it on the command line.

If `apply` stops or is interrupted, don't start it again right away. Read what it printed, wait a few minutes, and run
`watchtidy check` first. Don't call the services' own APIs to fix things: they have traps that can mark or delete a
whole
show. `watchtidy undo` is the way back.
