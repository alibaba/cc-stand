package platform

import "context"

type Approval struct {
	Profile, Self, Task, Instance, Title, ApplicantID, Applicant, Reason, Amount, FormDigest string
	Cents                                                                                    int64
	Expense, ReadOnly                                                                        bool
}
type ApprovalResolver interface {
	ActiveAccount() (string, string)
	Resolve(context.Context, Approval) (string, error)
}
type ApprovalReader interface {
	Pending(context.Context) ([]Approval, error)
}
