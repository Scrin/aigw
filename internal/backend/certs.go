package backend

import (
	"crypto/x509"
	"errors"
)

func certPool(pem []byte) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("holds no PEM certificates")
	}
	return pool, nil
}
