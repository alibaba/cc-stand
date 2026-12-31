package platform

import "github.com/alibaba/cc-stand/internal/owner"

// What more than one service says.
var (
	SignInExpired = owner.Say("setup.expired", "The sign-in took too long and expired. Start it again.")
	SignInDenied  = owner.Say("setup.denied", "The access was not allowed. Try again and press Allow. If your company blocks new apps, ask an admin to approve it.")
	SlowDown      = owner.Say("service.limit", "The service asked us to slow down. Wait a minute, then try again.")
	ProxyBlocked  = owner.Say("network.proxy", "The network proxy on this Mac blocked the connection. Check the proxy or VPN, then try again.")
)

// NoFiles is the answer of a connector that cannot send files, with the reason.
func NoFiles(why owner.Said) Attachments { return Attachments{Reason: why.Text, ReasonSaid: &why} }

// Noted adds a line under the preview.
func (a Attachments) Noted(note owner.Said) Attachments {
	a.Note, a.NoteSaid = note.Text, &note
	return a
}

// Explain sets the reason that the owner reads.
func (d *Delivery) Explain(why owner.Said) { d.Detail, d.Said = why.Text, why }
