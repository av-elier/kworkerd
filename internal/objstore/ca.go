package objstore

import "crypto/x509"

const maxCAFileBytes int64 = 1 << 20

// systemCertPool is a test hook for verifying SystemCertPool error handling.
var systemCertPool = x509.SystemCertPool

// LoadCAPool reads a PEM CA bundle (<= 1 MiB) from a pinned regular file and
// appends it to the system certificate pool. It fails if SystemCertPool errors
// or if the file contains no valid PEM certificates.
func LoadCAPool(caFile string) (*x509.CertPool, error) {
	data, err := readPinnedRegularFile(caFile, maxCAFileBytes)
	if err != nil {
		return nil, &PurgeError{Step: "CA bundle", Status: "could not be read safely"}
	}
	pool, err := systemCertPool()
	if err != nil || pool == nil {
		return nil, &PurgeError{Step: "CA bundle", Status: "could not load system certificate pool"}
	}
	if !pool.AppendCertsFromPEM(data) {
		return nil, &PurgeError{Step: "CA bundle", Status: "contained no valid PEM certificates"}
	}
	return pool, nil
}
