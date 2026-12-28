package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"blue-mail-api/internal/backup/storage"
)

type indexFilter struct {
	indexSelection
	from, to           time.Time
	minBytes, maxBytes *int64
}

type indexSourceSummary struct {
	OriginalDestinationID string    `json:"originalDestinationId"`
	Count                 int       `json:"count"`
	Bytes                 int64     `json:"bytes"`
	EarliestCompletedAt   time.Time `json:"earliestCompletedAt"`
	LatestCompletedAt     time.Time `json:"latestCompletedAt"`
}

func summarizeIndexSources(entries []storage.RecoveryIndexEntry) []indexSourceSummary {
	bySource := make(map[string]int)
	sources := make([]indexSourceSummary, 0)
	for _, entry := range entries {
		i, found := bySource[entry.DestinationID]
		if !found {
			bySource[entry.DestinationID] = len(sources)
			sources = append(sources, indexSourceSummary{
				OriginalDestinationID: entry.DestinationID,
				Count:                 1,
				Bytes:                 entry.Bytes,
				EarliestCompletedAt:   entry.CompletedAt,
				LatestCompletedAt:     entry.CompletedAt,
			})
			continue
		}
		source := &sources[i]
		source.Count++
		source.Bytes += entry.Bytes
		if entry.CompletedAt.Before(source.EarliestCompletedAt) {
			source.EarliestCompletedAt = entry.CompletedAt
		}
		if entry.CompletedAt.After(source.LatestCompletedAt) {
			source.LatestCompletedAt = entry.CompletedAt
		}
	}
	slices.SortFunc(sources, func(a, b indexSourceSummary) int {
		return cmp.Compare(a.OriginalDestinationID, b.OriginalDestinationID)
	})
	return sources
}

func (f *indexFilter) register(flags *flag.FlagSet) {
	f.indexSelection.register(flags)
	for name, bound := range map[string]*time.Time{"from": &f.from, "to": &f.to} {
		indexSelector(flags, name, "inclusive completion time (RFC3339 or UTC date)", func(value string) bool {
			var ok bool
			*bound, ok = storage.ParseRecoveryIndexTime(value, name == "to")
			return ok
		})
	}
	for name, bound := range map[string]**int64{"min-bytes": &f.minBytes, "max-bytes": &f.maxBytes} {
		indexSelector(flags, name, "inclusive ciphertext size in bytes", func(value string) bool {
			n, err := strconv.ParseUint(value, 10, 63)
			size := int64(n)
			*bound = &size
			return err == nil
		})
	}
}

func (f indexFilter) matches(entry storage.RecoveryIndexEntry) bool {
	return (f.from.IsZero() || !entry.CompletedAt.Before(f.from)) &&
		(f.to.IsZero() || !entry.CompletedAt.After(f.to)) &&
		(f.minBytes == nil || entry.Bytes >= *f.minBytes) &&
		(f.maxBytes == nil || entry.Bytes <= *f.maxBytes)
}

// Keep the original report order unless --newest-first is requested.
func latestReceiptsPerSource(entries []storage.RecoveryIndexEntry) ([]storage.RecoveryIndexEntry, error) {
	type candidate struct {
		entry storage.RecoveryIndexEntry
		tied  bool
	}
	latest := make(map[string]candidate)
	for _, entry := range entries {
		previous, found := latest[entry.DestinationID]
		switch {
		case !found || entry.CompletedAt.After(previous.entry.CompletedAt):
			latest[entry.DestinationID] = candidate{entry: entry}
		case entry.CompletedAt.Equal(previous.entry.CompletedAt):
			previous.tied = true
			latest[entry.DestinationID] = previous
		}
	}
	selected := make([]storage.RecoveryIndexEntry, 0, len(latest))
	for _, entry := range entries {
		current := latest[entry.DestinationID]
		if entry.ObjectKey != current.entry.ObjectKey {
			continue
		}
		if current.tied {
			return nil, fmt.Errorf("%w for source %q. Inspect without --latest-per-source and select by --object-key", storage.ErrRecoveryIndexTimeTie, entry.DestinationID)
		}
		selected = append(selected, entry)
	}
	return selected, nil
}

// Re-open a saved discovery without resolving provider credentials or making
// network calls. Each receipt is signed individually, not the inventory itself.
func runInspectIndex(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("inspect-index", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", "", "destination JSON")
	id := flags.String("destination", "", "configured destination ID")
	var bundle, keyEnv string
	registerIndexSource(flags, &bundle, &keyEnv)
	policyEnv := flags.String("network-policy-env", "", "deployment network policy environment reference")
	var filter indexFilter
	filter.register(flags)
	filter.registerAsOf(flags)
	var output string
	indexSelector(flags, "match-file", "match local ciphertext by SHA-256 and size", func(value string) bool {
		filter.matchFile = value
		return true
	})
	indexSelector(flags, "out", "save matching receipts in a new recovery index bundle", func(value string) bool {
		output = value
		return true
	})
	newest := flags.Bool("newest-first", false, "sort matching receipts by completion time, newest first")
	latestBySource := flags.Bool("latest-per-source", false, "select the latest matching signed upload per original destination")
	summary := flags.Bool("summary", false, "report counts and upload time ranges by original destination")
	var baseline string
	indexSelector(flags, "compare-with", "compare against another authenticated bundle for the same location", func(value string) bool {
		baseline = value
		return true
	})
	if flags.Parse(args) != nil || flags.NArg() != 0 || *config == "" || *id == "" || keyEnv == "" || bundle == "" {
		return errors.New("inspect-index requires --config, --destination, --index-key-env and --recovery-index-file; use inspect-index --help for filters")
	}
	if baseline != "" {
		var incompatible bool
		flags.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "compare-with", "config", "destination", "network-policy-env", "index-key-env", "recovery-index-file":
			default:
				incompatible = true
			}
		})
		if incompatible {
			return errors.New("--compare-with compares full bundles; omit filters, sorting, summary and export options")
		}
	}
	if !filter.validAsOf() || (!filter.asOf.IsZero() && (!filter.from.IsZero() || !filter.to.IsZero() || filter.minBytes != nil || filter.maxBytes != nil)) {
		return errors.New("use --as-of with --original-destination only, without other filters")
	}
	if *latestBySource && !filter.asOf.IsZero() {
		return errors.New("use --latest-per-source with --to for a cutoff across original destinations")
	}
	if (!filter.to.IsZero() && filter.from.After(filter.to)) || (filter.minBytes != nil && filter.maxBytes != nil && *filter.minBytes > *filter.maxBytes) {
		return errors.New("inspect-index requires ordered time and size bounds")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := backupIndexKeyFromEnv(keyEnv)
	if err != nil {
		return err
	}
	defer clear(key)
	policy, err := backupNetworkPolicyFromEnv(*policyEnv)
	if err != nil {
		return err
	}
	d, err := discoveryDestination(*config, *id, policy)
	if err != nil {
		return err
	}
	entries, err := readDiscoveryInventory(bundle, *d, key)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if baseline != "" {
		return compareIndexBundles(ctx, stdout, *d, entries, baseline, key)
	}
	// Verify even the receipts outside the requested range before filtering.
	inventoryCount := len(entries)
	entries, err = filter.selectEntries(ctx, entries)
	if err != nil {
		return err
	}
	entries = slices.DeleteFunc(entries, func(e storage.RecoveryIndexEntry) bool { return !filter.matches(e) })
	if *latestBySource {
		entries, err = latestReceiptsPerSource(entries)
		if err != nil {
			return err
		}
	}
	if *newest {
		slices.SortStableFunc(entries, newestReceiptFirst)
	}
	var total int64
	for _, entry := range entries {
		total += entry.Bytes
	}
	type inventoryReport struct {
		InventoryCount int    `json:"inventoryCount"`
		Total          int    `json:"total"`
		TotalBytes     int64  `json:"totalBytes"`
		RemoteVerified bool   `json:"remoteVerified"`
		Notice         string `json:"notice"`
	}
	report := inventoryReport{InventoryCount: inventoryCount, Total: len(entries), TotalBytes: total, Notice: "Offline inspection verifies only the listed receipts. It cannot prove completeness, freshness or remote availability. An empty source bundle cannot verify the index key."}
	if *summary {
		report.Notice = "Counts and time ranges cover matching signed receipts only. Offline inspection cannot prove completeness, freshness or remote availability. An empty source bundle cannot verify the index key."
	}
	if !filter.asOf.IsZero() {
		report.Notice += " Selection uses the signed upload completion time, not the snapshot creation time."
	}
	if *latestBySource {
		report.Notice += " Showing the latest matching signed upload per original destination."
	}
	if filter.matchFile != "" {
		report.Notice += " Local matches compare ciphertext SHA-256 and size only. Use verify for a restore drill."
	}
	if output != "" {
		if len(entries) == 0 {
			return errors.New("no matching recovery receipts to export")
		}
		if err := saveDiscoveryBundle(ctx, output, *d, entries, key); err != nil {
			return err
		}
		report.Notice += " Matching receipts saved in a new recovery index bundle."
	}
	var result any
	if *summary {
		result = struct {
			Sources []indexSourceSummary `json:"sources"`
			inventoryReport
		}{summarizeIndexSources(entries), report}
	} else {
		result = struct {
			Items []storage.RecoveryIndexEntry `json:"items"`
			inventoryReport
		}{entries, report}
	}
	if err := writeReportJSON(stdout, result); err != nil {
		if output != "" {
			return errors.New("recovery index bundle saved but cannot write its inventory")
		}
		return errors.New("cannot write recovery index inventory")
	}
	return nil
}
