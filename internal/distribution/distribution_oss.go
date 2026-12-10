//go:build ccstand_oss

package distribution

// With -tags ccstand_oss the binary is public by definition; keep ID() honest
// even if the ldflags stamp is forgotten. The overlay-injection vars stay at
// their public defaults under this tag because the overlay file is excluded.
func init() {
	if Distribution == Internal {
		Distribution = OSS
	}
}
