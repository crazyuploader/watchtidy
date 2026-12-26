# Using watchtidy

## Commands

| Command | What it does |
| --- | --- |
| `watchtidy check` | Shows the first ten titles in each list |
| `watchtidy check --all` | Shows every title |
| `watchtidy check --tui` | Opens a full-screen browser with the dates for each episode |
| `watchtidy check -o json` | Prints the full report as JSON |
| `watchtidy check --services trakt,mdblist` | Checks just these two |
| `watchtidy check --primary simkl` | Compares against SIMKL instead of Trakt |
| `watchtidy plan` | Writes the differences to `watchtidy-plan.yaml`, where you decide what to do |
| `watchtidy plan --from report.json` | Does the same with a saved JSON report, without signing in again |
| `watchtidy apply` | Carries out `watchtidy-plan.yaml`, or the plan you name |
| `watchtidy apply --dry-run` | Shows what `apply` would change |
| `watchtidy undo FILE` | Reverses what `apply` did, with the undo file that it wrote |

Trakt and SIMKL will ask you to approve access in the browser on every run. watchtidy doesn't save the tokens, and
revokes them when it's done.

The exit code is 0 if everything worked, even if a check finds something. It's 1 if something failed, 2 for a mistake in
the command, and 128 plus the signal number if you stop it (130 for Ctrl+C). Stopping early still signs you out. Press
Ctrl+C a second time if you don't want to wait for that.

## Config file

The config file is `watchtidy/config.yaml` inside `~/.config` on Linux, `~/Library/Application Support` on macOS, or
`%AppData%` on Windows.

```yaml
primary: trakt
services: [trakt, simkl, mdblist]
trakt:
  client_id: your-client-id
simkl:
  client_id: your-client-id
```

Client IDs aren't secret, but the MDBList key is. If anyone else can read the file, set `WATCHTIDY_MDBLIST_API_KEY`
instead. Every setting has a matching `WATCHTIDY_` variable. Flags override variables, and variables override the file.

## Reading the report

**Bulk mark**: ten or more plays dated within a minute of each other. Nobody watches that fast, so they were marked
together by a person or a program. `--bulk-min` changes the threshold.

**Suspect**: the episode isn't on your primary service, and every date it has comes from a bulk mark. Start here, but
don't assume they're all wrong. A list you once imported from another site gets bulk dates too, so these may be episodes
you did watch that your primary service is missing.

**Only on**: everything else that's on one service but not the other.

**Not compared**: episodes with no ID that another service would recognize. This is mostly anime on SIMKL.

**Completed without a single episode**: shows with the status "completed" and no episodes behind it.

If watchtidy can't tell whether two episodes are different, it assumes they're the same. You may miss a real difference
that way, but you won't be sent after one that isn't there.

## Making a plan

`watchtidy plan` writes a file like this:

```yaml
groups:
  - found: Marked in bulk on 14 Mar 2025 09:30 (51 episodes of 2 shows)
    found_on: SIMKL
    not_on: Trakt
    do: nothing # nothing, remove (from SIMKL) or copy (to Trakt)
    titles:
      - show: Night Harbor (2019)
        ids: {tmdb: 7, simkl: 1}
        plays:
          - {episode: S01E01, date: '2025-03-14T09:30:12Z', ids: {tvdb: 1001}}
```

Everything that was marked at the same time is in one group, because it's usually all right or all wrong. Set `do` to
`remove` if you never watched it, or to `copy` if you did and the other service is missing it. Delete the lines you
don't want to touch.

Nothing is selected for you. Only you know what you watched. If a title has a `note`, the services may have filed the
same thing differently, and you should probably leave it alone.

watchtidy never overwrites a plan. The file is your private viewing history, so be careful where you put it.

## Applying a plan

`watchtidy apply` reads your services again and leaves out everything that has changed since you made the plan. Then it
shows what's left and asks you to type how many plays to change.

Before the first change it writes an undo file next to your plan, such as `watchtidy-undo-20250314-093012.yaml`. It
starts with the smallest title and reads your history back to check it. If anything else changed, it stops. If all is
well, it does the rest and checks again. Trakt can take a few minutes to show a change, so be patient.

If you stop it halfway, the undo file still covers what may have changed. Wait a few minutes before you run `apply` or
`undo` again, so that the service has caught up.

Some things can't be undone completely, and `apply` warns you about the first three:

- Removing a film from SIMKL deletes the whole entry, including its rating.
- Undoing a film that was added to SIMKL does the same, even if it was on another list before.
- SIMKL and MDBList can't store a play without a date, so one that you remove from there is gone.
- MDBList takes a title off your watchlist when you add a play.
- If you have the same play twice, with the same minute, and remove one of them, undo sees the other and leaves it.

## Docker tags

`latest` is the newest release, and each version has its own tag. `main` follows the latest commit, and every commit on
`main` also has its short SHA as a tag. Add `-e TZ=Europe/Berlin` to see dates in your own time zone.
