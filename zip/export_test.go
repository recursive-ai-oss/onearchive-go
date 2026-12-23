package zip

// RecoverySteps is the number of bytes recovery looked at in memory while it
// opened r, one looked at twice counting twice.
func (r *Reader) RecoverySteps() int64 { return r.recoverySteps }
