# watchtidy

watchtidy finds the shows you never watched in your Trakt, SIMKL and MDBList history.

One bad import or sync can mark entire shows as watched, then copy the mess to every other service you've connected.
It's easy to miss for months. watchtidy compares your services against the one you trust and shows you what looks off.
It only reads, so running it can't make things worse.

```console
$ watchtidy check
Trakt (primary)  1,240 episodes, 180 films, 1,502 plays

SIMKL  1,291 episodes, 180 films, 1,471 plays
  1 bulk mark
        57  on 14 Mar 2025 09:30, 3 titles
  Suspect: not on Trakt, and only marked in bulk: 51 episodes of 2 shows
        39  Night Harbor (2019)
        12  Lantern Street (2008)

MDBList  1,240 episodes, 180 films, 1,502 plays
  Has the same films and episodes as Trakt.
```

## Status

Early days. `check` works today. Still to come are `plan`, which will write the proposed fixes to a file you can edit,
`apply`, which will make those changes after saving an undo file, and `undo`.

## Install

With [Homebrew](https://brew.sh), on macOS or Linux:

```sh
brew install --cask crazyuploader/tools/watchtidy
```

With Docker:

```sh
docker run --rm -it -e WATCHTIDY_TRAKT_CLIENT_ID -e WATCHTIDY_SIMKL_CLIENT_ID -e WATCHTIDY_MDBLIST_API_KEY \
  ghcr.io/crazyuploader/watchtidy check
```

Add `-e TZ=Europe/Berlin` to see dates in your own time zone. Each version has its own tag. The `main` tag
follows the latest commit, and every commit on `main` also has its short SHA as a tag.

With [Go](https://go.dev/dl/) 1.27 or newer:

```sh
go install github.com/crazyuploader/watchtidy/cmd/watchtidy@latest
```

You can also download a binary for Linux, macOS, Windows or BSD from the
[releases page](https://github.com/crazyuploader/watchtidy/releases).

## Set up

You'll need a credential for each service you want to check. watchtidy prompts for any that are missing, or you can put
them in a config file.

| Service | What you need | Where |
| --- | --- | --- |
| Trakt | Client ID of an API app, with `urn:ietf:wg:oauth:2.0:oob` as the redirect URI | [developer.trakt.tv/apps](https://developer.trakt.tv/apps) (needs a linked GitHub account) |
| SIMKL | Client ID of a V2 app, type "TV, devices & command line" | [simkl.com/settings/developer](https://simkl.com/settings/developer/) |
| MDBList | API key | [mdblist.com/preferences](https://mdblist.com/preferences) |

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

## Use

| Command | What it does |
| --- | --- |
| `watchtidy check` | Shows the first ten titles in each list |
| `watchtidy check --all` | Shows every title |
| `watchtidy check --tui` | Opens a full-screen browser with the dates for each episode |
| `watchtidy check -o json` | Prints the full report as JSON |
| `watchtidy check --services trakt,mdblist` | Checks just these two |
| `watchtidy check --primary simkl` | Compares against SIMKL instead of Trakt |

Trakt and SIMKL will ask you to approve access in the browser on every run. watchtidy doesn't save the tokens, and
revokes them when it's done.

The exit code is 0 when the check ran, whether or not it found anything. It's 1 if something failed, 2 for a mistake in
the command, and 128 plus the signal number if you stop it (130 for Ctrl+C). Stopping early still signs you out. Press
Ctrl+C a second time if you don't want to wait for that.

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

## Privacy

watchtidy only talks to the services you're checking, and it doesn't save anything. On SIMKL it asks for read-only
access. Trakt doesn't offer that, so the approval there covers writing too, but `check` has no code that writes.

## Develop

```sh
go test -race ./...
golangci-lint run
```

The tests don't need an account or a network connection. Read [docs/services.md](docs/services.md) before you touch
`internal/service`, because all three APIs have surprises.

## License

[MIT](LICENSE)

watchtidy uses Trakt but is not endorsed or certified by Trakt. The same goes for SIMKL and
MDBList.
