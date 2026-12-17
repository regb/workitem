// Command snapshot writes the model prices a build carries from models.dev.
// Run it with scripts/update-prices.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/regb/workitem/internal/pricing"
	"github.com/regb/workitem/internal/pricing/modelsdev"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: snapshot OUTPUT")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "update prices:", err)
		os.Exit(1)
	}
}

func run(output string) error {
	source := modelsdev.Source{}
	prices, err := source.Prices(context.Background())
	if err != nil {
		return err
	}
	data, err := pricing.Snapshot{Source: source.Name(), TakenAt: time.Now(), Prices: prices}.Encode()
	if err != nil {
		return err
	}
	if err := os.WriteFile(output, data, 0o644); err != nil {
		return err
	}
	fmt.Printf("%d prices\n", len(prices))
	return nil
}
