package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/iivvoo/gofunda/funda"
)

const usage = `Usage: gofunda <command> [options]

Commands:
  search     Search listings
  listing    Fetch a single listing by ID (prints raw JSON)
  latest-id  Print the highest listing ID currently in the search index

`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(1)
	}

	switch os.Args[1] {
	case "search":
		runSearch(os.Args[2:])
	case "listing":
		runListing(os.Args[2:])
	case "latest-id":
		runLatestID()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n%s", os.Args[1], usage)
		os.Exit(1)
	}
}

func runSearch(args []string) {
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	location := fs.String("location", "amsterdam", "city/area name; comma-separate for multiple")
	offeringType := fs.String("type", "buy", "buy or rent")
	sort := fs.String("sort", "newest", "newest|oldest|price_asc|price_desc|area_asc|area_desc|plot_desc|city|postcode")
	priceMin := fs.Int("price-min", 0, "minimum price in euros (0 = no limit)")
	priceMax := fs.Int("price-max", 0, "maximum price in euros (0 = no limit)")
	areaMin := fs.Int("area-min", 0, "minimum living area m² (0 = no limit)")
	areaMax := fs.Int("area-max", 0, "maximum living area m² (0 = no limit)")
	energyLabel := fs.String("energy-label", "", "energy labels, comma-separated (e.g. A,A+,A++)")
	radius := fs.Int("radius", 0, "search radius in km from a single location (valid: 1,2,5,10,15,30,50)")
	page := fs.Int("page", 0, "page number, 0-indexed, 15 results per page")
	fs.Parse(args)

	locations := strings.Split(*location, ",")
	for i := range locations {
		locations[i] = strings.TrimSpace(locations[i])
	}

	client := funda.NewClient()
	ctx := context.Background()

	var energyLabels []string
	if *energyLabel != "" {
		for _, l := range strings.Split(*energyLabel, ",") {
			energyLabels = append(energyLabels, strings.TrimSpace(l))
		}
	}

	results, err := client.SearchListings(ctx, funda.SearchParams{
		Location:     locations,
		OfferingType: *offeringType,
		Sort:         *sort,
		PriceMin:     *priceMin,
		PriceMax:     *priceMax,
		AreaMin:      *areaMin,
		AreaMax:      *areaMax,
		EnergyLabel:  energyLabels,
		RadiusKm:     *radius,
		Page:         *page,
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Found %d listings:\n\n", len(results))
	for i, r := range results {
		fmt.Printf("%2d. %-35s %s\n", i+1, r.Title, r.City)
		fmt.Printf("    €%d | %dm² | %d bed | %s | ID %d\n",
			r.Price, r.LivingArea, r.Bedrooms, r.EnergyLabel, r.GlobalID)
	}
}

func runLatestID() {
	client := funda.NewClient()
	ctx := context.Background()

	id, err := client.GetLatestID(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(id)
}

func runListing(args []string) {
	fs := flag.NewFlagSet("listing", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: gofunda listing <id>\n\n  <id>  tinyId (8+ digits, from funda.nl URL) or globalId (7 digits)\n")
	}
	fs.Parse(args)

	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(1)
	}

	client := funda.NewClient()
	ctx := context.Background()

	body, err := client.GetListing(ctx, fs.Arg(0))
	if err != nil {
		log.Fatal(err)
	}

	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		os.Stdout.Write(body)
		return
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}
