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

	// Search Amsterdam, page 0 (15 results max)
	results, err := client.SearchListings(ctx, funda.SearchParams{
		Location:     []string{"amsterdam"},
		OfferingType: "buy",
		Sort:         "newest",
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Found %d listings in Amsterdam:\n\n", len(results))
	for i, r := range results {
		fmt.Printf("%2d. %-35s %s\n", i+1, r.Title, r.City)
		fmt.Printf("    €%d | %dm² | %d bed | %s | ID %d\n",
			r.Price, r.LivingArea, r.Bedrooms, r.EnergyLabel, r.GlobalID)
	}
}
