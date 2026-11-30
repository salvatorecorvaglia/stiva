package storage

import "fmt"

type CapacityThresholds struct {
	LogicalBytes   int64 `json:"logicalWarningBytes"`
	MultipartBytes int64 `json:"multipartWarningBytes"`
}

type CapacityStatus struct {
	CapacityThresholds
	LogicalWarning   bool `json:"logicalWarning"`
	MultipartWarning bool `json:"multipartWarning"`
}

func (c CapacityThresholds) evaluate(usage *StorageUsage) CapacityStatus {
	return CapacityStatus{
		CapacityThresholds: c,
		LogicalWarning:     c.LogicalBytes > 0 && usage.LogicalBytes >= c.LogicalBytes,
		MultipartWarning:   c.MultipartBytes > 0 && usage.MultipartBytes >= c.MultipartBytes,
	}
}

// FormatCapacityPrometheus renders the same aggregate snapshot used by the
// console without copying the per-bucket list or rescanning metadata.
func (t *UsageTracker) FormatCapacityPrometheus() string {
	t.mu.RLock()
	snapshot := t.snapshot
	t.mu.RUnlock()
	if snapshot.Usage == nil {
		return ""
	}
	usage, status := snapshot.Usage, snapshot.Capacity
	return fmt.Sprintf(`# HELP stiva_storage_logical_bytes Logical bytes stored across object versions.
# TYPE stiva_storage_logical_bytes gauge
stiva_storage_logical_bytes{version="current"} %d
stiva_storage_logical_bytes{version="previous"} %d
# HELP stiva_storage_multipart_bytes Logical bytes in recorded multipart parts.
# TYPE stiva_storage_multipart_bytes gauge
stiva_storage_multipart_bytes %d
# HELP stiva_capacity_warning_bytes Configured capacity warning threshold in bytes; zero disables it.
# TYPE stiva_capacity_warning_bytes gauge
stiva_capacity_warning_bytes{area="logical"} %d
stiva_capacity_warning_bytes{area="multipart"} %d
# HELP stiva_capacity_warning Whether a configured capacity warning threshold was reached.
# TYPE stiva_capacity_warning gauge
stiva_capacity_warning{area="logical"} %d
stiva_capacity_warning{area="multipart"} %d
# HELP stiva_capacity_snapshot_timestamp_seconds Timestamp of the last successful capacity snapshot.
# TYPE stiva_capacity_snapshot_timestamp_seconds gauge
stiva_capacity_snapshot_timestamp_seconds %d
`, usage.CurrentBytes, usage.PreviousBytes, usage.MultipartBytes, status.LogicalBytes, status.MultipartBytes,
		warningGauge(status.LogicalWarning), warningGauge(status.MultipartWarning), snapshot.UpdatedAt.Unix())
}

func warningGauge(warning bool) int {
	if warning {
		return 1
	}
	return 0
}
