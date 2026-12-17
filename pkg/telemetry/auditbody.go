package telemetry

import "sync/atomic"

// defaultAuditBodyBytes keeps audit batches well under the collector's 4 MB message limit.
const defaultAuditBodyBytes = 16 << 10

var auditBodyBytes atomic.Int64

func init() { auditBodyBytes.Store(defaultAuditBodyBytes) }

// SetAuditBodyBytes sets how much of each Beckn body an audit record keeps; 0 keeps all of it.
func SetAuditBodyBytes(limit int) { auditBodyBytes.Store(int64(limit)) }

// AuditBodyBytes is how much of each Beckn body an audit record keeps.
func AuditBodyBytes() int { return int(auditBodyBytes.Load()) }
