# SignSide — Go backend

A Go backend for **SignSide** (called SignStream in the original code), a sign language avatar for YouTube videos, written by
[Ayush Bhagwat](https://github.com/MidNight91119).

Our team won first prize at the OpenAI DevDay Exchange Community Hackathon in New Delhi with
[the original TypeScript project](https://github.com/rshdhere/avatar-sign). After the event I
rewrote the backend in Go. [Explore the demo and a recorded API response](https://ayushbhagwat.com/projects/signside).

It serves the same HTTP API as the original. The original web app and Chrome extension run
against it without changes, and on the same input it returns the same sign tracks, checked
response by response against the TypeScript server (see [Parity](#parity-with-the-original)).

## What SignStream does

Most YouTube videos have captions but no sign language interpretation. For many Deaf viewers,
ASL is the first language and written English is the second. SignStream adds an animated
avatar next to the video that signs along with it.

The backend turns a YouTube video id into a **sign track**: every caption, translated into ASL
gloss, with a start time and duration for each sign:

```
"I am going to the store tomorrow"  ->  TOMORROW STORE I GO
"My name is Bob"                    ->  MY NAME FS:BOB        (FS = fingerspelled)
```

The browser player plays the track in sync with the video.

## How it works

```
 GET /api/sign-track?videoId=...
            │
            ▼
   ┌─────────────────┐  cache hit  ┌──────────────────────┐
   │ jobs.Manager    │────────────▶│ SQLite cache (kv)    │
   │ one job per     │             └──────────────────────┘
   │ video + lang    │  cache miss: start a goroutine, answer "processing" right away
   └────────┬────────┘
            ▼
   ┌─────────────────┐   ┌─────────────────┐   ┌──────────────────────────────┐
   │ 1. Captions     │──▶│ 2. Context      │──▶│ 3. Gloss (batches of 40)     │
   │ YouTube         │   │ Exa search:     │   │ Cerebras LLM, strict JSON    │
   │ Innertube API   │   │ topic, names,   │   │ schema, checked answer by    │
   │ json3 -> cues   │   │ jargon (4s max) │   │ answer; word rules fallback  │
   └─────────────────┘   └─────────────────┘   └──────────────┬───────────────┘
                                                              ▼
                                          ┌──────────────────────────────────────┐
                                          │ 4. Timing: fit each sign in its      │
                                          │ caption window (0.25s-1.2s), drop    │
                                          │ fillers first, never cut "NOT"       │
                                          └──────────────────────────────────────┘
```

Partial results are published after every batch, so the avatar can start signing before the
whole video is done. Ready tracks are cached forever; failures are cached for 10 minutes.

### Design notes

- **One job per video, shared by every caller.** Requests for a video that is already being
  built get the running job's progress and partial segments instead of starting a second build.
  `jobs.Manager` owns the in-flight map behind a mutex, and each job runs in its own goroutine.
- **Never fail the user because a provider failed.** A gloss batch whose model answer is
  invalid is retried once. A 429 is retried three times with exponential backoff (1s, 2s, 4s).
  After that the batch falls back to deterministic word rules (drop articles, map synonyms,
  fingerspell the rest), so a video always gets a track. Every model token is also checked
  against the sign dictionary: the player is never sent a sign it can't play.
- **One rate budget for the whole account.** `internal/budget` paces every Cerebras call from
  every job and retry: requests per minute and per hour, tokens per minute (charged up front
  from an estimate, then corrected with real usage), and concurrency. A 429 pauses everyone,
  respecting `Retry-After`. Waiting calls start in arrival order.
- **Paid Exa calls are deduplicated.** Identical searches that arrive together share one
  upstream call. Results are cached, empty answers only for five minutes, and errors not at all.
  Each search has a time limit, and errors come back as 502, 503 or 504 with a readable message.
- **Abuse limits.** Uncached videos and searches are rate limited per client IP. Cache rebuilds
  and caption uploads need an admin secret.
- **Testable without a network.** Every external dependency (YouTube, Exa, Cerebras, the clock)
  is an injected function or interface, so the tests use fakes and run offline.

## API

| Route | What it does |
|---|---|
| `GET /api/health` | `{ok, cerebras, exa}`: which providers are configured (never the keys) |
| `GET /api/sign-track?videoId=&lang=ASL` | The sign track; starts a background job on a cache miss. `&refresh=1` rebuilds it (admin only) |
| `GET /api/sign-track/{videoId}/vtt` | The gloss as a WebVTT subtitle file, for learners. Never starts a job |
| `POST /api/captions/{videoId}` | Admin: gloss an uploaded `.vtt` (raw body or form field `file`), for videos without captions |
| `GET /api/signs?lang=ASL` | Every sign the avatar can play |
| `GET /api/discover?q=` | YouTube videos about a topic (Exa) |
| `GET /api/sign-reference?word=` | How-to-sign pages for a word from trusted ASL sites (Exa) |

Errors are always `{"error": "CODE", "message": "..."}`.

## Run it

Needs Go 1.27.

```sh
cp .env.example .env     # add keys if you have them; everything works without
make run                 # http://localhost:8787
curl 'localhost:8787/api/sign-track?videoId=TwsgCHYmbbA'
```

Without a Cerebras key, every caption uses the rule-based gloss. Without an Exa key, glossing
works without context and `/api/discover` and `/api/sign-reference` answer 503.

`dictionary.json` lists the 733 signs the avatar can play; `DICTIONARY_PATH` points at it.
With no dictionary, every word is fingerspelled.

To run the original web app or extension against this server, start it on port 8787, the port
they already use.

```sh
make test     # unit + parity tests
make race     # the same, with the race detector
make lint     # gofmt + go vet
make docker   # container image (static binary on distroless)
```

## Parity with the original

The port has to give the same answers as the TypeScript server, so this is tested in two ways:

1. **Golden fixtures.** `scripts/parity/generate.ts` runs the original TypeScript functions on
   sample inputs and writes `testdata/parity.json`. The Go tests compare against it: caption
   cleanup, VTT parsing, caption merging and splitting, tokenising, the word-rule gloss, sign
   timing, the prompt text, and whole tracks built in batches. Places where JavaScript
   semantics matter (UTF-16 string length, what `\s` matches, `Math.round` ties, regex
   look-behind that Go's RE2 doesn't support) are handled in `internal/jsutil` and a
   hand-written tokenizer.
2. **Side by side.** `make parity ORIGINAL=../avatar-sign` starts the original Bun server and
   this one, sends both the same 28 requests (health, signs, caption upload as raw body and
   as a form, the finished track, VTT export, every validation and auth error, CORS), and
   diffs status codes, bodies and key headers. All 28 match.

I also fetched a real CS50 video (2:50, 61 captions) through both servers: the tracks were
identical, 449 signs each.

The test suite has 70 test functions across 13 packages and runs clean with `-race`.

## Layout

```
cmd/api            entry point: config, wiring, graceful shutdown
internal/httpapi   routes, CORS, validation, Exa lookup dedupe
internal/jobs      background builds, partial results, error TTL
internal/pipeline  captions -> context -> gloss batches -> overlap clipping
internal/gloss     LLM translation, retries, word-rule fallback, timing
internal/budget    account-wide request/token pacing
internal/cerebras  chat completions client (OpenAI-compatible)
internal/exa       search client, video context, discover, sign references
internal/youtube   Innertube player API client, caption track choice
internal/captions  json3 and WebVTT parsing, cleanup, normalisation
internal/cache     SQLite key-value cache with TTL (same file format as the original)
```

## Author

Built by [Ayush Bhagwat](https://github.com/MidNight91119). Based on SignStream, my team's
winning project at the OpenAI hackathon ([original TypeScript repo](https://github.com/rshdhere/avatar-sign)).

## License

Ayush’s original Go code is available under the [MIT license](LICENSE).
Material from the team’s original implementation retains its [Apache 2.0 license](LICENSES/Apache-2.0.txt).
See the [third-party credits](THIRD_PARTY_NOTICES.md) for details.
