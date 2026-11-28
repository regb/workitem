package contract

// WorktreeSnapshot is a read-only observation, not a durable checkout claim.
// Unavailable reports a missing checkout; InspectionProblem reports a failed
// inspection of a checkout that exists. Warnings retain adapter diagnostics.
type WorktreeSnapshot struct {
	Path, Head, Branch, Porcelain string
	Unavailable                   string
	InspectionProblem             bool
	Warnings                      []string
}
