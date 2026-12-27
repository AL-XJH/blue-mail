//go:build !linux

package app

func renameMaildirNoReplace(from, to string) error {
	return linkAndRemoveMaildirFile(from, to)
}
