package hostauth

// ManagedAuthFiles deliberately excludes the disk-only compatibility entries:
// their local identifiers must not be advertised as confirmed CPA indexes.
func ManagedAuthFiles() ([]HostAuthEntry, error) {
	entries, err := listAuthFilesRPC()
	if err == nil {
		authDirFromEntries(entries)
	}
	return entries, err
}
