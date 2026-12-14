package jobs

import "github.com/ldproxy/xtralink/model"

// FailureOutput is the Job output "failure" a processor writes when it
// refuses a Job for a reason the caller should see. ldproxy turns a failed
// Job carrying it into the HTTP status with detail, so every writer builds
// it here to keep the shape the same.
func FailureOutput(status int, typ, detail string) model.OutputValue {
	failure := map[string]any{"status": status, "detail": detail}
	if typ != "" {
		failure["type"] = typ
	}
	return model.OutputValue{Value: failure}
}
