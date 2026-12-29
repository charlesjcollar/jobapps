# bff

Backend-for-frontend: a small Go GraphQL API over the `jobs` table that also runs job scans.

> [!WARNING]
> **Local use only. Not for production.** No auth, hardcoded database credentials, and CORS open to
> any origin.

The schema is in [`graph/schema.graphqls`](graph/schema.graphqls).

- **Jobs**: `job`, `jobs` (filter, sort, paginate), `updateJob`, `addJob`, `companies`. New jobs are
  added by scans, or by hand with `addJob` for companies that can't be scanned. Hand-entered jobs
  are stored like scanned ones, so a plugin added later sees a job with the same company name and
  posting ID as already saved.
- **Scans**: `startScan`, `currentScan`, and the `scanUpdated` subscription

## Scans

`startScan` runs every registered plugin in the background and returns right away with the list of
plugins it will run. Each plugin scans one company's job board and returns the postings that pass
its filters. The orchestrator ([`scan/`](scan/)):

- runs up to 8 plugins at a time (`SCAN_CONCURRENCY`), each with a 2-minute timeout unless the
  plugin asks for more (`Timeout()`)
- records a plugin as failed if it returns an error, panics, times out, or returns a posting with
  an empty required field. The rest keep running
- saves partial results: a plugin that fails partway can return what it found before the error,
  and those postings are still saved
- saves only postings whose `(company name, posting ID)` isn't already in the database, so plugins
  can return every match they see
- runs one scan at a time: `startScan` during a scan returns the running scan

### Auto-expiration

Each plugin also marks saved postings that the company no longer lists as `EXPIRED`. Right after
fetching the site's list of open postings, the plugin calls `scan.ExpireMissing(ctx, companyName,
openPostingIDs)`, a shared helper in [`scan/expire.go`](scan/expire.go). The plugin runs it, not
the orchestrator; the orchestrator only passes the database in through `ctx`, the same way it
passes the logger.

- Only jobs that are **New**, **Interested** or **Not pursuing** are expired. Anything I've applied
  to (or further) keeps its status.
- The IDs passed are **every** open posting the site listed, before filters. A saved job that now
  fails a filter is still open, so it isn't expired.
- It's skipped when the list is incomplete (the fetch failed or stopped early), and when the site
  lists nothing at all, since both more likely mean the site broke.
- Safety limit: if more than half of a company's expirable saved jobs (and more than 5) go missing
  in one scan, nothing is expired and the run fails with an explanation. That pattern more likely
  means the site changed how it lists or identifies postings.
- The scan modal shows how many postings each plugin expired.

Progress is delivered by the `scanUpdated(id)` subscription, which sends the whole scan state
immediately and again whenever a plugin starts or finishes, then completes.

Scan state lives in memory only. Restarting the bff forgets past scans and stops one in progress.

## Plugins

```
plugins/
  registry.go          Register / All / Get
  all/all_gen.go       generated: imports every company folder
  internal/gen/        the generator
  shared/              code shared between companies (not plugins themselves)
    web/               polite HTTP client: per-host pacing, retries, backoff on 429
    eightfold/         client for career sites hosted on Eightfold
    greenhouse/        client for Greenhouse job boards (one request returns every posting)
    ashby/             client for Ashby job boards (one request, includes structured pay; or the
                       hosted pages, for boards with the API turned off)
    workable/          client for Workable job boards (one request returns every posting)
    workday/           client for Workday career sites (paged search, then one request per posting)
    successfactors/    client for SAP SuccessFactors career sites (HTML search and posting pages)
    jobtext/           HTML to text, years-of-experience and salary parsing, US place names
  netflix/             one folder per company
    netflix.go         Criteria (the filters) at the top, then the scan
    netflix_test.go
    testdata/          made-up API responses for tests
  demo/                fake plugins, only registered when DEMO_PLUGINS=true
```

### Running one plugin (debugging)

`cmd/plugin` runs a single plugin against the live site and prints what it keeps. It never writes
to the database.

```sh
go run ./cmd/plugin                # list plugins
go run ./cmd/plugin netflix        # run it; print kept postings
go run ./cmd/plugin -v netflix     # also log each rejected posting with the reason, and each request
go run ./cmd/plugin -json netflix  # JSON output
go run ./cmd/plugin -db netflix    # also read the database and list saved postings that would
                                   # expire (read-only; DATABASE_URL or the local docker database)
```

Without `-db`, the expiration check is skipped.

### Changing a plugin's filters

Each plugin keeps its filters in a `Criteria` value at the top of its main file (e.g.
`netflix/netflix.go`). Edit it, check with `go run ./cmd/plugin -v <id>`, then rebuild.

Every plugin's `TitleExcludes` skips frontend, mobile app and contract roles: titles containing
Frontend / Front-End / Front End, Android / iOS / Mobile, or Contract / Contractor (whole words).
New plugins should do the same. Most also exclude Staff; Stripe doesn't (see below).

### Adding a plugin

1. Create `plugins/<company>/` with a type implementing `scan.Plugin`:

   ```go
   type Plugin interface {
       Name() string                                     // shown in the UI
       Scan(ctx context.Context) ([]store.NewJob, error) // postings that pass the filters
   }
   ```

   Register it from `init()`: `plugins.Register("<company>", New(...))`. Implement
   `Timeout() time.Duration` too if it needs longer than 2 minutes.
2. Use `shared/web` for HTTP so requests are paced and retried. If the company's job board runs on
   a system another plugin already uses, build on that client in `shared/`. Otherwise add one there.
3. Log with `scan.Logger(ctx)`: `Debug` for each rejected posting and its reason, `Warn` for
   problems that don't stop the scan. Return errors that say what failed and where (URL, status),
   since they're shown in the UI.
4. Call `scan.ExpireMissing(ctx, companyName, openPostingIDs)` right after fetching the list of
   open postings (see [Auto-expiration](#auto-expiration)). Pass every posting the site listed,
   not just the ones that pass the filters, and build the IDs exactly as for `store.NewJob`. Skip
   it if the list is incomplete. Return its error along with the postings.
5. Write tests against an `httptest` server serving made-up responses in `testdata/`.
6. Regenerate the import list: `go run ./plugins/internal/gen` (the Docker build does this too).

### Removing a plugin

Delete its folder. `docker compose up -d --build` regenerates the import list. To run Go locally
afterwards, run `go run ./plugins/internal/gen` first; until then the build fails with
`package jobapps/bff/plugins/<company> is not in std`.

### Netflix

Netflix's careers site is on Eightfold. The plugin searches for "Software Engineer", applies the
title, level, country and work-arrangement (no hybrid or on-site) checks to the search results, and then fetches the full posting
only for the jobs that pass, to check years of experience and read the salary range. The site
rate-limits its search API at around 6 requests a minute (it sends no rate-limit headers), so the
plugin waits 12 seconds between search pages and 3 seconds between posting fetches, backs off for
20 seconds or more on a 429, and allows itself 15 minutes. A scan takes about 4 minutes.

### Airbnb

Airbnb's careers site lists postings from Greenhouse (board `airbnb`), so the plugin makes a single
request to the public Greenhouse Job Board API and gets every posting with its description. It
keeps US postings whose `Workplace Type` is `Remote`, which the site labels "Live and Work
Anywhere". A posting counts as US if its location or one of its offices says United States, USA or
US. It then applies the title rules and the years-of-experience rule. If no posting has a
`Workplace Type` field at all, the run fails rather than quietly keeping nothing, since that means
Airbnb renamed the field.

### Alpaca

Alpaca's careers page also lists postings from Greenhouse (board `alpaca`): one request, no detail
fetches. Alpaca is remote-first and has no workplace-type field, so the plugin reads the free-text
location ("Remote - Americas", "Global Anywhere", "Remote - Europe, Americas"):

- The location or an office must say Remote or Anywhere.
- The location must name North America, Americas, America, Global, Anywhere, United States, USA or
  US. "South America" doesn't count as "America". If the location is just "Remote", the offices
  decide.
- Titles tied to another country or region (Canada, APAC, EMEA, Europe, Japan, Singapore, ...) are
  dropped unless they also name an allowed region ("US or Canada").
- Title rules are the same as the other plugins, plus Alpaca's "Full-Stack" spelling, "Product
  Engineer" titles, and excluding "Quality" (quality-engineering roles).

### Monarch Money

Monarch's board is on Ashby (`jobs.ashbyhq.com/monarchmoney`). One request to Ashby's public posting
API returns every listed posting with its description and pay, so the salary comes from Ashby's
structured compensation rather than the description text. The plugin keeps postings whose workplace
type is Remote and whose locations include the US ("Remote (US)") or just "Remote"; "Remote
(Canada)" and "Remote (non-US)" alone don't count. Monarch writes combined levels like
"(Senior/Staff/Principal)" into titles; a combined level counts as its lowest, so "Software Engineer
(Senior/Staff)" is kept and "(Staff/Principal)" isn't. Monarch's standing "Future Engineering
Opportunities" posting is kept as an allowed title.

### Block

Block's careers page (`block.xyz/careers/jobs`) is built from its Greenhouse board ("block"), which
holds every brand's postings. Each posting is saved under its brand's name ("Block", "Cash App",
"Square", "Afterpay"), and auto-expiration checks every brand name. The plugin keeps postings whose
"Career Site Function" is Software Engineering (the page's Teams filter) and that are marked "Position
open to remote", with a US location. Block lists a remote role under its hub city, so the saved location
is "Remote (US)". The salary is Block's US pay zones combined: the lowest zone's minimum to the highest
zone's maximum. Many of Block's Senior postings ask for 7+ or 8+ years and are dropped by the 6-year
limit; raise `MaxYearsRequired` in `Criteria` to keep them.

### Upstart

Upstart's careers page (`careers.upstart.com`) is built from its Greenhouse board ("upstart"). The
plugin keeps software engineer, backend and full stack titles ("Software Engineer II" counts as
"Software Engineer") and skips frontend, mobile and contract titles. One of the posting's locations must be
remote in the US, e.g. "United States | Remote"; Upstart joins several locations with ";" and each is
checked on its own. The salary is the first range in the description, which is the US one (a Canada
range in CAD may follow).

### Okta

Okta's careers page (`okta.com/company/careers`) is built from its Greenhouse board ("okta"). Okta
marks remote roles with remote "offices" named by state or region ("Oregon Remote", "US Remote West
Coast", "Ireland Remote"), while the location field usually names a hub city. The plugin keeps
postings where an office or location is remote and names a US place (the country, a state, or D.C.;
the list is `jobtext.USPlaces`), and saves those remote places as the location. Titles follow the
usual rules: software engineer, backend and full stack, no frontend, mobile or contract roles. Okta states one salary range,
for a named area (often the San Francisco Bay Area).

### Wikimedia Foundation

The Wikimedia Foundation's jobs page (`wikimediafoundation.org/jobs/`) is a hand-edited page linking
to its Greenhouse board ("wikimedia"), so the plugin reads the board. The Foundation is remote-first
and hires in many countries; most postings say only "Remote". The plugin keeps postings whose
location is remote anywhere ("Remote", "Remote (Worldwide)") or remote in a US place, and drops
remote-elsewhere ones ("Remote - Europe"). Titles follow the usual rules (Wikimedia marks contract work
"(Contract)" in the title, so those are skipped). Each
description states the pay range for US-based applicants ("US$ 116,633 to US$ 181,243"); hourly
rates aren't saved as a salary.

### Tekmetric

Tekmetric's careers page (`tekmetric.com/careers`) loads its openings from its Greenhouse board
("tekmetric"). Every Tekmetric posting lists the "Remote" office, even ones based only in Houston, so
the plugin goes by the location field alone: it keeps postings where one of the choices (joined with
" or ") is remote in the US ("Remote", "Remote, US", "Houston, Texas or Remote") or is just the
country ("United States"). Titles follow the usual rules. Postings usually don't state pay.

### Avaya

Avaya's careers site (`careers.avaya.com`) runs on SAP SuccessFactors, which has no public JSON API,
so `shared/successfactors` reads the server-rendered search pages (25 postings each, paged with
`startrow`) and each candidate's posting page. robots.txt allows both. Titles and location are
checked on the search results; only candidates' pages are fetched, for the description (years of
experience and the "pay range … from $X to $Y", which Avaya says covers salary plus bonus). Remote US
roles are written "Virtual, US" or "Virtual, FL, US"; the last part is the country code, so "Virtual,
CA" is Canada. Avaya's senior roles ask for 10+ years, so its `MaxYearsRequired` is 10, not 6. The
search page's Category filter has no categories on this site: picking one shows "no open positions
matching" followed by the 10 most recent postings, so the plugin checks every posting, and the client
treats a no-matches page as empty.

### Cherry

Cherry's Ashby board (`jobs.ashbyhq.com/withcherry`) has Ashby's posting API turned off (it answers
404), so `ashby.HostedClient` reads the hosted pages instead: the board page embeds every posting's
title, team, location and workplace type in `window.__appData`, and each candidate's own page adds its
description. robots.txt allows these pages (it disallows only `/api/` and a few others). The pages
don't say when a posting went up, so Cherry jobs have no posted date, and Cherry doesn't list pay.
Titles follow the usual rules, plus "Mid-Level Software Engineer"; postings must be remote in the US
(Cherry also hires engineers in Istanbul).

### Stripe

Stripe's careers site (`stripe.com/careers/search`) also lists Bridge and Privy roles. Its search page
loads results 20 at a time from a private search service, so the plugin gets the full list of open
postings from Stripe's public Greenhouse board (`stripe`) in one request. Greenhouse's location text
is free-form ("N/A", or "Seattle" for a remote role), so each posting whose title passes is checked on
its own stripe.com page (`/careers/listing/<slug>/<id>`; a wrong slug redirects to the right one).
That page embeds the posting's locations, employment type, description, posted date and US base
salary range in `__NAUTILUS_HYDRATION_DATA__`, a script tag in the "seroval" format that
`stripe/hydration.go` decodes. That's about 55 page requests a scan, roughly a minute.

Postings must list "Remote in United States" and be "Full time". Roles that stripe.com says are "no
longer open" but Greenhouse still lists are expired too. Stripe often leaves the level out of titles,
so unlike other plugins Staff titles are kept, and `MaxYearsRequired` is 10 because Staff roles ask for
10+ years.

### Affirm

Affirm's careers page uses Greenhouse (board `affirm`). Affirm is remote-first and posts each role
once per country, so the location field ("Remote US", "Remote Canada", "Remote Poland") decides; the
offices list every country a role is open in. Senior and Software Engineer II titles are kept;
Software Engineer I and Early Career roles aren't. Postings give two US base pay ranges, and both
are saved: "$173,000 – $233,000 (CA, WA, NY, NJ, CT: $195,000 – $255,000)", where the first is
for all other states.

### Figma

Figma's careers page uses Greenhouse (board `figma`). Titles leave the level out ("Software Engineer -
Distributed Systems") and one posting hires across levels, so its pay range is wide ("$153,000 –
$376,000"). Locations name the hubs, but most US roles can also be held remotely: the location ends in
"United States" ("San Francisco, CA • New York, NY • United States"), and the description says "can be
held from one of our US hubs or remotely in the United States". A posting is kept if either says so,
including roles remote only within a US time zone ("remotely within the Eastern US time zone").

### ElevenLabs

ElevenLabs' careers page uses Ashby's posting API (board `elevenlabs`). It doesn't use levels ("We don't
have job titles"), so titles are plain ("Full-Stack Engineer (Backend Leaning)"), and postings don't
list pay. Nearly every posting is marked Remote, and its location fields list only a sample of
countries. The description's Location section says where the role can really be held, and it can be
wider: "can be executed globally", "anywhere in the United States", "anywhere in Europe and the US
East Coast", "any location in Poland". A posting is kept if a location field names a US place, or the
Location section names the US or says it's open worldwide; sentences about offices don't count. The
saved location is that section's first sentence.

### CircleCI

CircleCI's careers page uses Greenhouse (board `circleci`). Most roles are remote, and the location
field lists the choices as free text in several styles: "Canada (Remote), United States (Remote)",
"Remote, US OR Remote, Canada", "Remote (USA)", "Remote; Remote United States". A posting is kept if one
choice (split on "OR" or ";") says Remote and names the US; office roles just name a city ("San
Francisco"). Pay is listed per country and, in the US, per metro zone ("US SF Bay Area (Metro Zone 3)",
"US Metro Zone 2", "US General"); the saved salary spans the US zones ("$165,000 – $255,000"). The
first range in the text is often the Canadian one in CAD, so the generic salary parser isn't used.

### Bantyr

Bantyr's careers page (`bantyr.io/careers`) is an app that reads Bantyr's own API: one request lists
every open role (id and title only), then one request per role whose title passes returns its
description and qualifications. Titles put the focus first ("Payment Processing Software Engineer",
"Founding Senior Backend Engineer", "API Engineer"), so the title only has to *contain* an allowed role.
Most descriptions end in a terms line, "Remote · Full-time or part-time · $150,000–$200,000 per year
for full-time"; it must say Remote and offer full time. Some postings have no terms line and say nothing
about where the role is held; those are kept, with no location. Qualifications state years without the
word "experience" ("4+ years building backend systems"), so years are read from each qualification
(skipping "Nice to have" ones). Postings have no posted date.

### Facet

Facet's careers page (`facet.com/careers`) blocks automated requests, but its roles come from Workable
(account `facetwealth`, `apply.workable.com/facetwealth`), and Workable's public widget API returns
every posting with its description in one request. Facet hires remotely across the US: postings are
marked remote and list "United States". A posting is kept if it's marked remote, one of its locations
is in the US, and it's full time (kept when the employment type is blank). Pay comes from the
description ("$110,000 - $130,000 base salary + bonus"). (An older Ashby board named `facet` is
empty.)

### Murmuration

Murmuration's job board is on Workable (account `murmuration`), read with the shared Workable client.
Postings are marked remote, list "United States", and say "open to candidates anywhere in the United
States". Instead of a pay range, the "Location and Compensation" section gives one starting salary
("The starting salary for this position is $190,576"), sometimes one per level ("$196,105 at the M3
level and $228,497 at the M4 level"); the saved salary is that figure, or the span of the levels, marked
"starting". Requirements sometimes state years without the word "experience" ("10+ years in software
engineering"), so lines that start with a number of years count too.

### DuckDuckGo

DuckDuckGo's hiring page (`duckduckgo.com/hiring`) loads its roles from Ashby (board `duck-duck-go`),
read with the shared Ashby client. It's remote-first: a posting's location is a country ("USA
(Remote)", "United States (Remote)") or just "Remote", which lists the countries it hires in (often 30
or so) as secondary locations, or none. A posting is kept if a location names the US, or it's "Remote"
with no countries listed. Pay is one figure per level and region in the description's COMPENSATION
section ("- United States: $239,033 USD"); Ashby's compensation field doesn't always match it, so the
description's US figure is saved, falling back to the field.

### Headway

Headway's job board is on Ashby (board `headway`), read with the shared Ashby client. Most remote
postings are marked Remote, with the hubs (San Francisco, Seattle, New York) as other locations. A few
older, always-open postings ("Senior Fullstack Software Engineer", posted 2024) have no workplace type, a
New York primary location and "Remote" among the others; those count as remote. Pay comes from the
compensation field. Requirements sometimes state years without the word "experience" ("5 or more
years in platform, infrastructure, or SRE roles"); `jobtext.YearsRequiredInLines` counts those lines
(Murmuration uses it too).

### Mercury

Mercury's careers page uses Greenhouse (board `mercury`). Most postings can be held from an office or
remotely, and the location says so: "San Francisco, CA, New York, NY, Portland, OR, or Remote within
Canada or United States"; office-only roles just name cities. A posting is kept if its location offers
remote work in the US. Pay is in the Total Rewards section per region: usually "US employees (any
location)", saved as is; some postings pay the big metros more ("US employees in New York City, Los
Angeles, Seattle, or the San Francisco Bay Area" and "US employees outside of ..."), and the saved salary
is the range outside them followed by the metro range in parentheses. Postings with the custom field
"Hide on Mercury jobs page?" set are skipped (but still count as open for expiration).

### Ramp

Ramp's careers page uses Ashby (board `ramp`), read with the shared Ashby client. Most roles are Hybrid
at the New York HQ, and the remote option shows up as another location: "New York, NY (HQ)" with "San
Francisco, CA", "Remote (US)" and "Remote (Canada)". A posting is kept if one of its locations is remote
in the US ("Remote (US)"), or it's marked Remote with a US location, including a "City, ST" one
(`jobtext.NamesUSStateCode`). Pay comes from the compensation field. "Senior Engineer, Backend, ..." is an
allowed title prefix here.

### Toast

Toast's careers site (`careers.toasttab.com`) is built on Greenhouse (board `toast`), and the plugin
reads Greenhouse's API rather than the site, whose robots.txt asks crawlers not to run searches. Remote
US roles say so in the location, in several spellings ("Remote, US", "Remote - US", "Remote USA",
"Remote, United States"); Canadian ones say "Remote - Canada". Some postings list an office instead and
give the real answer at the top of the description ("Location: Remote, US", "Location(s): US (remote),
Boston (hybrid), or New York (hybrid)"); those count, and the description's line is saved as the
location. Pay is listed per geographic zone, and all zones are saved ("Zone A: $159,000 – $254,000; Zone
B: ...; Zone C: ...").

### Acorns

Acorns' careers page (`acorns.com/career-opportunities`) loads its postings from Ashby (board `Acorns`,
capitalized). Acorns is remote-first and hires in the US, so almost every posting's location is just
"Remote", with no country; the plugin counts that as remote in the US. The compensation field is empty,
so pay comes from the description's closing line ("The pay range for this position ... is expected to
be between $188,200 and $221,400/year", sometimes with a dash or without dollar signs). Hourly ranges
aren't saved.

### Zillow

Zillow's careers site is on Workday (`zillow.wd5.myworkdayjobs.com/Zillow_Group_External`), read with
the shared Workday client: a paged search (20 per page, about 11 pages) lists every posting, then one
request per posting whose title and listed location pass. Workday's search is a POST, so the shared `web`
client has `PostJSON`, with the same pacing and retries as GET. Workday answers 429 after a burst of
requests a second or so apart, so Zillow's requests are 3 seconds apart and a scan takes a minute or two.
Remote US roles are listed as "Remote-USA" or a state ("Remote-CA") with the workplace type Remote.
Titles are "Software Development Engineer" and "Senior Software Development Engineer". Years are stated
plainly ("8+ years of professional software engineering experience"), and postings that don't say are
kept. Pay is listed per group of states; the saved salary spans them, marked "(by state)".

### Companies that can't be scanned

- **Indeed** (checked 2026-11). Indeed lists its own jobs only on its own site
  (`indeed.com/cmp/Indeed/jobs`), and that page and Indeed's job search answer non-browser clients
  with a Cloudflare captcha (HTTP 403). Getting past it would mean mimicking a browser, which the
  rate-limit rule forbids. Indeed has no public board on Greenhouse, Ashby, Lever, SmartRecruiters,
  Eightfold or Workday (its Workday tenant isn't public).

## Subscriptions over SSE

`POST /graphql/stream` takes a normal GraphQL request body containing a subscription and responds
with `text/event-stream`: an `event: next` message per result, then `event: complete`. This is the
"distinct connections" mode of the GraphQL over SSE protocol, built on the standard library.

```sh
curl -N localhost:8080/graphql/stream -H 'Content-Type: application/json' \
  -d '{"query":"subscription { scanUpdated(id: \"1\") { running plugins { name status error } } }"}'
```

## Stack

- Go standard library HTTP server
- [graph-gophers/graphql-go](https://github.com/graph-gophers/graphql-go): schema-first, no code generation
- [lib/pq](https://github.com/lib/pq): Postgres driver for `database/sql`

## Layout

```
main.go                HTTP server, config, CORS
graph/schema.graphqls  GraphQL schema (embedded into the binary)
graph/resolver.go      Job queries/mutations, input validation
graph/scan.go          Scan query/mutation/subscription
graph/stream.go        Subscriptions over SSE
graph/scalars.go       Date and DateTime scalars
scan/scan.go           Scan orchestrator
plugins/               Company scan plugins (see above)
cmd/plugin/            CLI to run one plugin without the database
store/store.go         All SQL
```

## Running

With the rest of the stack (from the repo root):

```sh
docker compose up -d --build
```

Or locally against the compose database:

```sh
docker compose up -d db flyway
go run .
```

| Env var | Default |
|---------|---------|
| `DATABASE_URL` | `postgres://jobapps:jobapps@localhost:5432/jobapps?sslmode=disable` |
| `ADDR` | `:8080` |
| `SCAN_CONCURRENCY` | `8` |
| `DEMO_PLUGINS` | unset (set to `true` to enable demo plugins) |

Endpoints: `POST /graphql`, `POST /graphql/stream`, `GET /healthz`.

## Tests

```sh
go test ./...
```

The scan, plugin and SSE tests need nothing else. Plugin tests use made-up responses, never the
live sites. The job tests run against a real Postgres and are skipped
unless `TEST_DATABASE_URL` is set. Each one creates a throwaway schema, applies `db/migrations` into
it, and drops it afterwards, so existing data is never touched:

```sh
docker compose up -d db
TEST_DATABASE_URL='postgres://jobapps:jobapps@localhost:5432/jobapps?sslmode=disable' go test ./...
```
