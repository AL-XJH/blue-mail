package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strings"

	"blue-mail-api/internal/backup/catalog"
)

func runPublish(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("publish", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("catalog", "", "existing private artifact directory shared with the API")
	input := flags.String("in", "", "existing encrypted age artifact")
	digest := flags.String("expected-sha256", "", "ciphertext SHA-256 from a trusted receipt")
	maxBytes := flags.Int64("max-bytes", catalog.MaxArtifactBytes, "maximum ciphertext size (at most the API limit)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *dir == "" || *input == "" || *digest == "" {
		return errors.New("publish requires --catalog, --in and --expected-sha256")
	}
	if *maxBytes < 1 || *maxBytes > catalog.MaxArtifactBytes {
		return errors.New("--max-bytes must be between 1 byte and the API limit")
	}
	key, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(os.Getenv("BLUE_MAIL_BACKUP_SECRET_KEY")))
	if err != nil || len(key) != 32 {
		return errors.New("BLUE_MAIL_BACKUP_SECRET_KEY must be a Base64-encoded 32-byte key")
	}
	entry, err := catalog.Publish(ctx, *dir, *input, *digest, key, *maxBytes)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(entry)
}
