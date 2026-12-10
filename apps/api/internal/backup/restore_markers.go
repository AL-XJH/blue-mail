package backup

// Marker names are shared by restore preparation, install verification and API
// startup so a guard rename cannot leave one path checking stale files.
const (
	RestoreIncompleteMarkerName = ".lanqin-restore-incomplete"
	RestoreActivationMarkerName = ".lanqin-restore-not-activated"
	RestoreOnlineReportName     = "backup-online.json"
)

// RestoreActivationGuardNames returns the files whose presence means restored
// data has not completed the explicit install or rollback transaction.
func RestoreActivationGuardNames() []string {
	return []string{RestoreIncompleteMarkerName, RestoreActivationMarkerName, RestoreOnlineReportName}
}
