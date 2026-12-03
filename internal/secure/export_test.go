package secure

// SetOffered changes what this ferry offers, to play a peer that offers
// only some capabilities; the returned function restores it.
func SetOffered(caps []string) func() {
	old := offered
	offered = caps
	return func() { offered = old }
}
