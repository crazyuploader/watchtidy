# API quirks

Some of this is in the official docs. The rest is how the APIs behaved in December 2026.

## Trakt

- To add a play without a date, send `"unknown"`. Trakt stores it as 1 January 1970.
- Seconds are dropped, so compare dates by the minute after a write.
- History can lag a few minutes behind a write. Wait and read it again before deciding that something is missing.
- If a new play comes in while you're paging, everything shifts and you can get the same play twice.
- Different episodes can share a TVDB ID. In one show, two whole seasons had the same ones.
- Pages hold up to 250 plays.
- While you poll for the device token, the answer is just a status code: 400 means keep waiting, 410 means the code
  expired and 418 means the user said no.

## SIMKL

- **Never send a show without episodes to `/sync/history` or `/sync/history/remove`.** SIMKL takes it to mean every
  episode, and marks or deletes them all. This is probably how sync tools end up filling a history with shows nobody
  watched.
- You get one write per second, so batch as many shows as you can into each one.
- `include_all_episodes=yes` makes up episodes. Use `original`.
- An anime entry is often a single season that starts again at 1. `full_seasons_tmdb` and `full_anime_seasons` add the
  numbers other services use. If an episode has no `tmdb` block, don't fall back on its own number, even if it looks
  right.
- If `ext_ids` is set, the TMDB numbers may belong to a different show.
- Removing a film deletes its whole library entry, and there's no way to remove only the date.
- An episode has one date. Adding it again changes nothing.
- Anime films are listed under anime. Everyone else lists them as films.
- Only `/sync/add-to-list` can set a show to "completed", and SIMKL changes that to "watching" if it thinks the show is
  still running.
- Rate limiting can show up as a 400 with the error `RATE_LIMIT` as well as a 429.

## MDBList

- Plays of the same thing less than 12 hours apart are merged into one.
- A play without a date gets the current time. SIMKL does this too. Neither can store "unknown".
- `plays=all` returns every play. Without it you only get the latest date for each episode.
- Episode numbers follow TMDB.
- A film and a show can have the same TMDB ID. If an import mixes them up, a film turns into an unrelated show.
- Exports can put specials in season -1. Everywhere else they're in season 0.
- The API key goes in the URL, so keep URLs out of errors and logs.
