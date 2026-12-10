//go:build !linux

package storage

// 非 Linux 平台没有可移植的目录 fsync；保持现有发布行为。
func syncDownloadDirectory(string) error { return nil }
