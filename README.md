# gofunda

Go client for [funda.nl](https://www.funda.nl) — the Netherlands' largest real estate platform.

## Credit

This is a Go port of [pyfunda](https://github.com/0xMH/pyfunda) by [0xMH](https://github.com/0xMH).

All the hard work — the reverse engineering of Funda's undocumented internal mobile API, the discovery of the `*.funda.io` infrastructure, the TLS fingerprinting to match the Android app's JA3, the Elasticsearch `_msearch/template` query format, and the dual-ID resolution logic — was done entirely by 0xMH. I needed the same functionality in Go, so I transvibecode'd the Python code.

If this is useful to you, go star [pyfunda](https://github.com/0xMH/pyfunda). That's where the real work happened.

## Installation

```bash
go get github.com/iivvoo/gofunda/funda
```

Requires Go 1.21+.

## Quick start

```go
package main

import (
    "context"
    "fmt"
    "log"

    "github.com/iivvoo/gofunda/funda"
)

func main() {
    client := funda.NewClient()
    ctx := context.Background()

    results, err := client.SearchListings(ctx, funda.SearchParams{
        Location:     []string{"amsterdam"},
        OfferingType: "buy",
        Sort:         "newest",
    })
    if err != nil {
        log.Fatal(err)
    }

    for i, r := range results {
        fmt.Printf("%2d. %s, %s — €%d | %dm² | %d bed | %s\n",
            i+1, r.Title, r.City, r.Price, r.LivingArea, r.Bedrooms, r.EnergyLabel)
    }
}
```

## API reference

### `NewClient() *Client`

Creates a `Client` whose TLS handshake matches the Funda Android app. The custom `DialTLSContext` uses [uTLS](https://github.com/refraction-networking/utls) to reproduce the app's JA3 fingerprint. All requests time out after 30 seconds.

```go
client := funda.NewClient()
```

---

### `(*Client) SearchListings(ctx, SearchParams) ([]SearchResult, error)`

Searches Funda's Elasticsearch index. Returns up to 15 results per page.

```go
results, err := client.SearchListings(ctx, funda.SearchParams{
    Location:     []string{"amsterdam", "rotterdam"},
    OfferingType: "buy",
    PriceMin:     200000,
    PriceMax:     500000,
    AreaMin:      60,
    ObjectType:   []string{"house"},
    Sort:         "newest",
    Page:         0,
})
```

#### `SearchParams`

| Field | Type | Description |
|-------|------|-------------|
| `Location` | `[]string` | City or area names, e.g. `["amsterdam"]`. Multiple values are ORed. |
| `OfferingType` | `string` | `"buy"` (default) or `"rent"` |
| `PriceMin` | `int` | Minimum price in euros. 0 = no lower bound. |
| `PriceMax` | `int` | Maximum price in euros. 0 = no upper bound. |
| `AreaMin` | `int` | Minimum living area in m². 0 = no lower bound. |
| `AreaMax` | `int` | Maximum living area in m². 0 = no upper bound. |
| `ObjectType` | `[]string` | Property types. Default: `["house", "apartment"]`. |
| `EnergyLabel` | `[]string` | Energy labels to filter on, e.g. `["A", "A+", "A++"]`. nil = no filter. |
| `RadiusKm` | `int` | Search radius in km from a single `Location` entry. Valid values: 1, 2, 5, 10, 15, 30, 50 (other values snap to nearest). Requires exactly one location; ignored if multiple locations are given. 0 = disabled. |
| `Sort` | `string` | Sort order (see table below). |
| `Page` | `int` | Zero-indexed page number. 15 results per page. |
| `Availability` | `[]string` | Availability statuses to include. Valid values: `"available"`, `"negotiations"`, `"sold"`. nil = `["available", "negotiations"]`. `"sold"` is translated to the API's `"unavailable"` internally. |

**Sort values:**

| Value | Description |
|-------|-------------|
| `newest` | Most recently published first |
| `oldest` | Oldest listings first |
| `price_asc` | Lowest price first |
| `price_desc` | Highest price first |
| `area_asc` | Smallest living area first |
| `area_desc` | Largest living area first |
| `plot_desc` | Largest plot area first |
| `city` | Alphabetically by city |
| `postcode` | Alphabetically by postcode |

#### `SearchResult`

| Field | Type | Description |
|-------|------|-------------|
| `GlobalID` | `int` | Funda's internal numeric listing ID |
| `Title` | `string` | Street name and house number combined |
| `StreetName` | `string` | Street name |
| `HouseNumber` | `string` | House number |
| `HouseNumberSuffix` | `string` | House number suffix (e.g. `"2"`, `"A"`) |
| `City` | `string` | City name |
| `Postcode` | `string` | Postal code |
| `Province` | `string` | Province name |
| `Neighbourhood` | `string` | Neighbourhood name |
| `Price` | `int` | Asking price in euros (selling or rental) |
| `PriceCondition` | `string` | `"kosten_koper"` (k.k.) or `"vrij_op_naam"` (v.o.n.) |
| `LivingArea` | `int` | Living area in m² |
| `PlotArea` | `int` | Plot area in m² |
| `Bedrooms` | `int` | Number of bedrooms |
| `Rooms` | `int` | Total number of rooms |
| `EnergyLabel` | `string` | Energy label (e.g. `"A"`, `"B"`) |
| `ObjectType` | `string` | Property type (e.g. `"house"`, `"apartment"`) |
| `OfferingType` | `string` | `"buy"` or `"rent"` |
| `Availability` | `string` | `"available"`, `"negotiations"`, or `"sold"` |
| `ConstructionType` | `string` | Construction type (e.g. `"resale"`) |
| `PublishDate` | `string` | ISO 8601 publication timestamp |
| `DetailURL` | `string` | Relative URL path (e.g. `"/detail/koop/amsterdam/..."`) |
| `Agent` | `SearchAgent` | Listing broker (see below) |
| `Photos` | `[]string` | Up to 5 thumbnail IDs |

**`SearchAgent`:**

| Field | Type | Description |
|-------|------|-------------|
| `ID` | `int` | Broker ID |
| `Name` | `string` | Broker name |
| `Association` | `string` | Professional association (e.g. `"NVM"`) |

---

### `(*Client) GetLatestID(ctx) (int, error)`

Returns the highest `GlobalID` currently in Funda's search index by fetching the first page of newest buy listings. Useful as a starting point for polling new listings by ID.

```go
id, err := client.GetLatestID(ctx)
fmt.Println(id) // e.g. 7852306
```

---

### `(*Client) PollNewListings(ctx, sinceID, maxConsecutiveMisses int, offeringType string, delay time.Duration) <-chan PollResult`

Scans for new listings by incrementing `GlobalID`s sequentially against the detail API, bypassing Elasticsearch. This catches listings before they appear in search results. Despite the name (kept in sync with pyfunda), this is a **finite scan**, not a persistent watcher — it terminates after hitting enough consecutive misses.

Starts at `sinceID+1` and stops after `maxConsecutiveMisses` consecutive non-200 responses. 429 rate-limit responses are retried after a 5-second pause without counting as a miss. Pass `"buy"` or `"rent"` to filter by offering type; empty string returns all. `delay` is inserted between each request (200ms is a reasonable default). The channel is closed when the scan completes. Cancel `ctx` to stop early (useful for low starting IDs with high miss thresholds).

```go
id, err := client.GetLatestID(ctx)

for result := range client.PollNewListings(ctx, id, 100, "buy", 200*time.Millisecond) {
    fmt.Printf("ID %d: %s\n", result.ID, result.Body)
}
```

Use `SetPollLogger` to observe skipped IDs:

```go
client.SetPollLogger(func(id, status int) {
    fmt.Fprintf(os.Stderr, "skip %d (status %d)\n", id, status)
})
```

`PollResult` fields:

| Field | Type | Description |
|-------|------|-------------|
| `ID` | `int` | The GlobalID that was fetched |
| `Body` | `[]byte` | Raw JSON response from the detail API |

---

### `(*Client) GetListing(ctx, id string) ([]byte, error)`

Fetches a single listing's full detail JSON by ID. Returns the raw response body.

IDs with 8 or more digits are treated as `tinyId`s (the public-facing ID visible in Funda URLs). Shorter IDs are treated as `globalId`s. If a `tinyId` lookup returns 404, the `globalId` endpoint is tried as a fallback.

```go
// By tinyId (from a funda.nl URL)
body, err := client.GetListing(ctx, "43117443")

// By globalId (internal Funda ID)
body, err := client.GetListing(ctx, "7852306")
```

The raw JSON contains 70+ fields including photos, floorplans, coordinates, price, broker details, and listing dates. See [pyfunda's listing reference](https://github.com/0xMH/pyfunda#listing) for the full field inventory.

---

### `(*Client) Get(ctx, url string) ([]byte, int, error)`

Low-level GET with listing-style headers and transparent gzip decompression. Returns body, HTTP status code, and error.

```go
body, status, err := client.Get(ctx, "https://listing-detail-page.funda.io/...")
```

---

### `(*Client) Post(ctx, url string, body []byte, forSearch bool) ([]byte, int, error)`

Low-level POST with transparent gzip decompression. When `forSearch` is `true`, search headers (including `Referer` and `Accept`) are used; otherwise listing headers are used. Returns body, HTTP status code, and error.

```go
body, status, err := client.Post(ctx, "https://listing-search-wonen.funda.io/...", ndjson, true)
```

---

## Funda API endpoints

The table below documents the endpoints currently used. Update this section when endpoints or template IDs change.

| Purpose | URL | Method | Key headers |
|---------|-----|--------|-------------|
| Listing by tinyId | `https://listing-detail-page.funda.io/api/v4/listing/object/nl/tinyId/{id}` | GET | `X-Funda-App-Platform: android` |
| Listing by globalId | `https://listing-detail-page.funda.io/api/v4/listing/object/nl/globalId/{id}` | GET | `X-Funda-App-Platform: android` |
| Search | `https://listing-search-wonen.funda.io/_msearch/template` | POST (NDJSON) | `Referer: https://www.funda.nl/` |

**Search NDJSON format:**

```
{"index":"listings-wonen-searcher-alias-prod"}
{"id":"search_result_20250805","params":{...}}
```

The template ID (`search_result_20250805`) and index name (`listings-wonen-searcher-alias-prod`) are the values observed in live traffic. If Funda rotates these, update the constants `searchTemplateID` and `searchIndex` in `funda/client.go`.

---

## Disclaimer

This is an unofficial library not affiliated with, authorised by, or endorsed by Funda. It uses Funda's undocumented internal mobile API. Use may violate Funda's Terms of Service. Use responsibly, avoid excessive requests, and use for personal or research purposes only.

## License

AGPL-3.0 — same as the upstream [pyfunda](https://github.com/0xMH/pyfunda) project this is derived from.
