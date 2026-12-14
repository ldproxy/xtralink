package workflows

// Failure is the error a flow:fail step ends its run with. A non-zero
// Status makes it a structured failure, one a caller can report as that
// status with Detail; Status 0 is a technical failure like any other step
// error. Callers find it with errors.As through the engine's wrapping.
type Failure struct {
	Status int
	Type   string
	Detail string
}

func (f Failure) Error() string {
	if f.Detail == "" {
		return "flow:fail"
	}
	return f.Detail
}
