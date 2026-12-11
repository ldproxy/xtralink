// Package check is the result model of `xtralink validate`: each service
// the config names reports a list of results, one per thing it checked.
package check

type Status int

const (
	OK Status = iota
	Warn
	Fail
	Skip
)

func (s Status) String() string {
	switch s {
	case OK:
		return "ok"
	case Warn:
		return "warn"
	case Fail:
		return "fail"
	default:
		return "skip"
	}
}

func (s Status) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

type Result struct {
	// Service is what was checked, e.g. "redis" or "package foo".
	Service string `json:"service"`
	// Name is the aspect of it, e.g. "connect" or "access".
	Name   string `json:"name"`
	Status Status `json:"status"`
	Detail string `json:"detail,omitempty"`
}

func Passed(service, name, detail string) Result {
	return Result{Service: service, Name: name, Status: OK, Detail: detail}
}

func Warned(service, name, detail string) Result {
	return Result{Service: service, Name: name, Status: Warn, Detail: detail}
}

func Failed(service, name string, err error) Result {
	return Result{Service: service, Name: name, Status: Fail, Detail: err.Error()}
}

func Skipped(service, name, detail string) Result {
	return Result{Service: service, Name: name, Status: Skip, Detail: detail}
}

// FromError is Passed without an error and Failed with one.
func FromError(service, name string, err error) Result {
	if err != nil {
		return Failed(service, name, err)
	}
	return Passed(service, name, "")
}
