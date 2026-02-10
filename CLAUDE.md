# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Build & Run

```bash
go build .     # produces ./gofunda binary
./gofunda      # runs the demo in main.go
```

No tests or linter configured yet. Verify changes by building and running.

## Architecture

Go client for the Funda.nl real estate API, reverse-engineered from the Funda Android (Flutter/Dart) app. Files:

- **`funda/client.go`** — `package funda`; `Client` struct with TLS fingerprinting and all API logic
- **`main.go`** — thin demo that exercises Client methods
- **`README.md`** — user-facing docs; **keep this in sync with the API at all times**

## README maintenance

Whenever you change `funda/client.go`, also update `README.md`:

- If a method signature changes, update its section under **API reference**.
- If a struct field is added, removed, or renamed (`SearchParams`, `SearchResult`), update the corresponding table.
- If an endpoint URL, index name (`searchIndex`), or template ID (`searchTemplateID`) changes, update the **Funda API endpoints** table and the NDJSON format block.
- If sort options change, update the sort values table.

### Client design

`NewClient()` builds an `http.Client` with a custom `DialTLSContext` that uses [uTLS](https://github.com/refraction-networking/utls) to reproduce the app's JA3 fingerprint. Two header generators (`listingHeaders`, `searchHeaders`) produce per-request Datadog trace IDs matching observed app traffic.

Exported methods:
- `Get(ctx, url)` / `Post(ctx, url, body, forSearch)` — low-level, return `([]byte, statusCode, error)`, handle gzip transparently
- `GetListing(ctx, id)` — fetches a single listing; resolves tinyId vs globalId (8+ digits = tinyId first, fallback on 404)
- `SearchListings(ctx, SearchParams)` — POSTs NDJSON to Funda's Elasticsearch `_msearch/template` endpoint, returns parsed `[]SearchResult`

### Funda API endpoints

| Purpose | URL | Method | Headers |
|---------|-----|--------|---------|
| Listing detail | `listing-detail-page.funda.io/api/v4/listing/object/nl/{tinyId\|globalId}/...` | GET | `listingHeaders` (includes `x-funda-app-platform: android`) |
| Search | `listing-search-wonen.funda.io/_msearch/template` | POST (NDJSON) | `searchHeaders` (includes `referer`, `accept`) |

### Reference implementation

The upstream Python implementation is [pyfunda](https://github.com/0xMH/pyfunda) by 0xMH. Use it as a reference for API behavior, request formats, and additional query types not yet ported (polling, price history via Walter Living API). It is not checked in to this repository.
