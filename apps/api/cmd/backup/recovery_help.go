package main

// Keep recovery help available on hosts without a checkout or provider access.
func recoveryHelp(command string) string {
	const policy = `

Private storage
  --network-policy-env NAME   Approved network policy`
	const bundle = `--recovery-index-file FILE --index-key-env NAME`
	const cutoff = `--as-of TIME --original-destination ID`
	const cutoffTime = `RFC3339 time or end of UTC day`
	const archive = `

Decryption
  --identity-file FILE or --password-file FILE

Receipt (choose one source)
  A. Trusted digest
     --expected-sha256 HEX [--expected-bytes N]
  B. Signed index
     --config FILE --destination ID
     ` + bundle + `
     Match by --match-input (hash --in, up to 5 GiB), --sha256 HEX
     or --object-key KEY. Narrow with --original-destination ID.
     Or use ` + cutoff + ` alone (ties fail).
     Latest by ` + cutoffTime + `. Inventory may be partial.
     Keep the index key separate from the decryption credential.

Other options
  --max-bytes N               Total payload bytes
  --max-entries N             Archive entry count
  --network-policy-env NAME   Approved policy for private storage`
	switch command {
	case "discover":
		return `backup discover --config FILE --destination ID \
                --index-key-env NAME --out NEW_FILE

Save observed signed receipts in a new bundle.

Before discovery
  Set NAME to the original Base64 index key in the environment.
  For Google Drive, use the original folder.

Next step
  backup inspect-index --help` + policy
	case "inspect-index":
		return `backup inspect-index --config FILE --destination ID \
                     ` + bundle + `

Verify receipts offline before filtering. Remote status is unknown.
Search filters
  --original-destination ID   Original destination on the receipt
  --object-key KEY            Exact object key or Drive file ID
  --sha256 HEX                Full ciphertext digest
  --match-file FILE           Local SHA-256 and size (5 GiB max)
  --from TIME, --to TIME      Inclusive RFC3339 times or UTC dates
  --min-bytes N, --max-bytes N  Inclusive ciphertext size bounds

Select one signed upload by time (skip the search filters above)
  ` + cutoff + `
  Latest matching upload by ` + cutoffTime + `. Ties fail.

Results
  --latest-per-source         Latest match per source (ties fail)
  --newest-first              Sort by upload completion time
  --summary                   Show counts, bytes and times by source ID
  --out NEW_FILE              Save matches in a private index bundle
  --compare-with FILE         Compare full bundles. Use alone.
  --network-policy-env NAME   Approved policy for private storage`
	case "fetch":
		return `backup fetch --config FILE --destination ID --out NEW_FILE

Download only the encrypted file.

Receipt (choose one source)
  A. Trusted digest
     --object-key KEY --expected-sha256 HEX [--expected-bytes N]
  B. Signed index
     ` + bundle + `
     Match by --object-key KEY or --sha256 HEX.
     Narrow with --original-destination ID or the object key.
     Or select the latest signed upload by a cutoff (ties fail)
       ` + cutoff + `
       ` + cutoffTime + `. Inventory may be incomplete.

Optional limit
  --max-bytes N   Ciphertext bytes (default 1 GiB, max 5 GiB)` + policy
	case "verify":
		return `backup verify --in FILE --workspace PRIVATE_DIR

Run an offline restore drill. Temporary plaintext is removed afterward.` + archive
	case "restore":
		return `backup restore --in FILE --out NEW_DIR

Stage verified data in a new directory. Live services remain unchanged.` + archive
	}
	return ""
}
