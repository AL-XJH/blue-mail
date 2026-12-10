//go:build !unix

package online

// 非 Unix 平台没有可移植的目录 fsync；保持现有发布行为。
func syncSQLiteDirectory(string) error { return nil }
