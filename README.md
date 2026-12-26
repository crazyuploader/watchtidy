# watchtidy

[![CI](https://github.com/crazyuploader/watchtidy/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/crazyuploader/watchtidy/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/crazyuploader/watchtidy)](https://github.com/crazyuploader/watchtidy/releases/latest)
[![License](https://img.shields.io/github/license/crazyuploader/watchtidy)](LICENSE)

Finds the shows you never watched in your Trakt, SIMKL and MDBList history.

One bad import or sync can mark entire shows as watched, then copy the mess to every other service you've connected.
watchtidy compares your services against the one you trust and shows you what looks off.

```console
$ watchtidy check
Trakt (primary)  1,240 episodes, 180 films, 1,502 plays

SIMKL  1,291 episodes, 180 films, 1,471 plays
  1 bulk mark
        57  on 14 Mar 2025 09:30, 3 titles
  Suspect: not on Trakt, and only marked in bulk: 51 episodes of 2 shows
        39  Night Harbor (2019)
        12  Lantern Street (2008)
```

## Install

```sh
brew install --cask crazyuploader/tools/watchtidy
```

Or use `go install github.com/crazyuploader/watchtidy/cmd/watchtidy@latest`, the Docker image
`ghcr.io/crazyuploader/watchtidy`, or a binary from the [releases page](https://github.com/crazyuploader/watchtidy/releases).

## Set up

watchtidy asks for these when you run it. You can also put them in a [config file](docs/usage.md#config-file).

| Service | What you need |
| --- | --- |
| Trakt | Client ID of an [API app](https://developer.trakt.tv/apps), with `urn:ietf:wg:oauth:2.0:oob` as the redirect URI |
| SIMKL | Client ID of a [V2 app](https://simkl.com/settings/developer/), type "TV, devices & command line" |
| MDBList | [API key](https://mdblist.com/preferences) |

## Use

```sh
watchtidy check        # show what looks wrong
watchtidy check --tui  # browse it, with dates
watchtidy plan         # write it to a file where you decide what to remove or copy
watchtidy apply        # carry out the plan
watchtidy undo FILE    # reverse what apply did
```

Only `apply` and `undo` change your accounts. They show you what will change and ask first. `apply` saves an undo file,
starts with one small title, and checks the result before it does the rest.

"Suspect" doesn't always mean wrong. A list you once imported from another site looks the same, so check before you act.
The [usage guide](docs/usage.md) explains the report, the plan file and all the options.

## Privacy

watchtidy only talks to the services you're checking, doesn't keep you signed in, and saves nothing except your plan and
undo files.

## Contributing

Run `go test -race ./...` and `golangci-lint run`. The tests don't need an account. All three APIs have surprises, so
read [docs/services.md](docs/services.md) before you change `internal/service`.

[MIT](LICENSE) licensed. watchtidy uses Trakt but is not endorsed or certified by Trakt. The same goes for SIMKL and
MDBList.
