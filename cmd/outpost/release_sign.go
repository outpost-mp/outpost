package main

// Signed release checksums. The build workflow (.github/workflows/build.yml)
// signs each release's SHA256SUMS file with an Ed25519 key kept as a
// repository secret and publishes the signature as SHA256SUMS.sig. A
// controller that follows the default repository's releases refuses a release
// whose signature is missing or wrong, so changing a release's files (with a
// stolen token, or through the release page) is not enough to get a binary
// installed: that takes the signing key, or a commit on main.
//
// It does not protect against someone who can push to main (the workflow
// would sign their build), and it is not code signing: Windows and macOS
// still see an unsigned program.
//
// Not checked, on purpose: a repository the owner chose themselves (their
// fork has another key or none) and a branch build chosen in the Updates tab
// (those are built outside main, where the key is not available).

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"io"
	"strings"
)

// releaseSigningKey is the public half of the signing key: 32 bytes, base64.
// Empty means releases are not signed yet and nothing is checked. The build
// workflow fails if its secret does not belong to this key.
var releaseSigningKey = "D3uH2zcCT/GP+fE9GGHMKG20mTBMltSmYWKusUF6ZAA="

const sumsSigName = "SHA256SUMS.sig"

// sumsSigRequired reports whether a release from src on this channel must
// carry a valid signature.
func sumsSigRequired(src updSource, branch string) bool {
	return releaseSigningKey != "" && branch == "" && src == defaultSource()
}

// verifySums checks sig (base64 of a raw Ed25519 signature, as the workflow
// writes it) over the exact bytes of SHA256SUMS.
func verifySums(sums, sig []byte, key string) error {
	pub, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("the signing key built into this version is not usable")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return errors.New(sumsSigName + " is not a signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), sums, raw) {
		return errors.New("the signature in " + sumsSigName + " does not match SHA256SUMS")
	}
	return nil
}

// checkSumsSig fetches the release's signature and checks it against sums.
func checkSumsSig(ctx context.Context, src updSource, tag string, assets map[string]ghAsset, sums []byte, token string) error {
	a, ok := assets[sumsSigName]
	if !ok {
		return errors.New("release " + tag + " has no " + sumsSigName + " (its checksums are not signed); not installing")
	}
	resp, err := src.get(ctx, a.downloadURL(token != ""), "application/octet-stream", token)
	if err != nil {
		return err
	}
	sig, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if err != nil {
		return err
	}
	if err := verifySums(sums, sig, releaseSigningKey); err != nil {
		return errors.New("release " + tag + ": " + err.Error() + "; not installing")
	}
	return nil
}
