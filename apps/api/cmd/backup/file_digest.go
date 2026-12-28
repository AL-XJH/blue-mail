package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
)

// Read once through a bounded stream and reject a changed or replaced file.
// The result describes local bytes only. Trust comes from a separate receipt.
func localFileSHA256(ctx context.Context, name string, limit int64) (string, int64, error) {
	invalid := errors.New("cannot hash a stable regular file within the size limit")
	before, err := os.Lstat(name)
	if err != nil || !before.Mode().IsRegular() || before.Size() < 1 || before.Size() > limit {
		return "", 0, invalid
	}
	file, err := os.Open(name)
	if err != nil {
		return "", 0, invalid
	}
	defer file.Close()
	unchanged := func(info os.FileInfo, err error) bool {
		return err == nil && os.SameFile(before, info) && info.Size() == before.Size() && info.ModTime().Equal(before.ModTime())
	}
	if !unchanged(file.Stat()) {
		return "", 0, invalid
	}
	hash := sha256.New()
	n, err := io.Copy(hash, fileContextReader{ctx, io.LimitReader(file, before.Size()+1)})
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	if err != nil || n != before.Size() || !unchanged(file.Stat()) || !unchanged(os.Lstat(name)) {
		return "", 0, invalid
	}
	return hex.EncodeToString(hash.Sum(nil)), n, nil
}

type fileContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r fileContextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}
