package main

import (
	"cmp"
	"context"
	"errors"
	"io"
	"slices"

	"blue-mail-api/internal/backup/storage"
)

type changedIndexReceipt struct {
	Baseline storage.RecoveryIndexEntry `json:"baseline"`
	Current  storage.RecoveryIndexEntry `json:"current"`
}

type indexComparison struct {
	CurrentCount   int                          `json:"currentCount"`
	BaselineCount  int                          `json:"baselineCount"`
	UnchangedCount int                          `json:"unchangedCount"`
	OnlyInCurrent  []storage.RecoveryIndexEntry `json:"onlyInCurrent"`
	OnlyInBaseline []storage.RecoveryIndexEntry `json:"onlyInBaseline"`
	Changed        []changedIndexReceipt        `json:"changed"`
	RemoteVerified bool                         `json:"remoteVerified"`
	Notice         string                       `json:"notice"`
}

func compareIndexBundles(ctx context.Context, stdout io.Writer, d storage.Destination, current []storage.RecoveryIndexEntry, path string, key []byte) error {
	baseline, err := readDiscoveryInventory(path, d, key)
	if err != nil {
		return errors.New("cannot authenticate comparison baseline for the selected destination")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	report := indexComparison{
		CurrentCount:   len(current),
		BaselineCount:  len(baseline),
		OnlyInCurrent:  []storage.RecoveryIndexEntry{},
		OnlyInBaseline: []storage.RecoveryIndexEntry{},
		Changed:        []changedIndexReceipt{},
		Notice:         "Comparison covers observed signed receipts only and cannot prove an upload, deletion or remote availability. An empty bundle cannot verify the index key on its own.",
	}
	// Each validated bundle has at most one receipt per object at this location.
	// An original destination ID change on the same object is a receipt change.
	before := make(map[string]storage.RecoveryIndexEntry, len(baseline))
	for _, entry := range baseline {
		before[entry.ObjectKey] = entry
	}
	byObject := func(a, b storage.RecoveryIndexEntry) int {
		return cmp.Compare(a.ObjectKey, b.ObjectKey)
	}
	slices.SortFunc(current, byObject)
	for _, newer := range current {
		old, wasPresent := before[newer.ObjectKey]
		delete(before, newer.ObjectKey)
		switch {
		case !wasPresent:
			report.OnlyInCurrent = append(report.OnlyInCurrent, newer)
		case old != newer:
			report.Changed = append(report.Changed, changedIndexReceipt{Baseline: old, Current: newer})
		default:
			report.UnchangedCount++
		}
	}
	for _, old := range before {
		report.OnlyInBaseline = append(report.OnlyInBaseline, old)
	}
	slices.SortFunc(report.OnlyInBaseline, byObject)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := writeReportJSON(stdout, report); err != nil {
		return errors.New("cannot write recovery index comparison")
	}
	return nil
}
