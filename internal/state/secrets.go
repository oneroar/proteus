package state

// LegacySecretsFile is where proteus kept generated secrets before they moved
// to .proteus.env; secrets.MigrateLegacy moves them over.
func (d Dir) LegacySecretsFile() string { return d.path("secrets.json") }
