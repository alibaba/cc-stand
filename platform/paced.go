package platform

// Paced is implemented by adapters whose service counts every call. A sync asks
// before it touches anything, so the hub's own rhythm costs no calls. asked is
// true when the owner pressed Sync. An error says why no read happens now.
type Paced interface {
	ReadDue(asked bool) error
	// OpenDue says whether opening this conversation may read it again.
	OpenDue(conversationID string) error
}
