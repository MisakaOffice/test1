package distnet

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
)

const (
	manifestDomain = "cloudos-distnet/1/manifest\x00"
	rosterDomain   = "cloudos-distnet/1/roster\x00"
	signedOverhead = ed25519.PublicKeySize + ed25519.SignatureSize
)

// SignManifest signs the exact bytes under this node's TLS identity.
func (node *Node) SignManifest(payload []byte) (SignedManifest, error) {
	return node.sign(payload, manifestDomain, MaxManifestBytes)
}

func (node *Node) sign(payload []byte, domain string, limit int) (SignedManifest, error) {
	if err := node.ctx.Err(); err != nil {
		return SignedManifest{}, err
	}
	if len(payload) == 0 || len(payload) > limit {
		return SignedManifest{}, fmt.Errorf("distnet: invalid signed payload size")
	}
	data := append([]byte(nil), payload...)
	return SignedManifest{
		Bytes: data, PublicKey: append([]byte(nil), node.key.Public().(ed25519.PublicKey)...),
		Signature: ed25519.Sign(node.key, signatureMessage(domain, sha256.Sum256(data))),
	}, nil
}

// VerifyManifest checks the signature, session digest and expected seed pin.
func VerifyManifest(manifest SignedManifest, session Session, originPin string) error {
	if !validSession(session) || !validDigest(originPin) {
		return ErrIntegrity
	}
	return verifyManifest(manifest, session.ManifestSHA256, originPin)
}

func verifyManifest(manifest SignedManifest, digest, originPin string) error {
	if len(manifest.Bytes) == 0 || len(manifest.Bytes) > MaxManifestBytes {
		return ErrIntegrity
	}
	hash := sha256.Sum256(manifest.Bytes)
	if fmt.Sprintf("%x", hash) != digest {
		return ErrIntegrity
	}
	return verifySignedDigest(manifest, manifestDomain, originPin, hash)
}

func verifySigned(signed SignedManifest, domain, originPin string) error {
	return verifySignedDigest(signed, domain, originPin, sha256.Sum256(signed.Bytes))
}

func verifySignedDigest(signed SignedManifest, domain, originPin string, digest [sha256.Size]byte) error {
	if len(signed.Bytes) == 0 || len(signed.PublicKey) != ed25519.PublicKeySize || len(signed.Signature) != ed25519.SignatureSize {
		return ErrIntegrity
	}
	pub := ed25519.PublicKey(signed.PublicKey)
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil || (originPin != "" && sha(spki) != originPin) ||
		!ed25519.Verify(pub, signatureMessage(domain, digest), signed.Signature) {
		return ErrIntegrity
	}
	return nil
}

func signatureMessage(domain string, digest [sha256.Size]byte) []byte {
	return append([]byte(domain), digest[:]...)
}

func (node *Node) FetchManifest(ctx context.Context, peer Peer, session Session, originPin string) (SignedManifest, error) {
	if !validDigest(originPin) {
		return SignedManifest{}, ErrIntegrity
	}
	var manifest SignedManifest
	err := node.contentCall(ctx, peer, "/manifest", wireRequest{Session: session}, func(response *http.Response) error {
		var err error
		manifest, err = readSigned(response, MaxManifestBytes)
		if err != nil {
			return err
		}
		return VerifyManifest(manifest, session, originPin)
	})
	if err != nil {
		return SignedManifest{}, err
	}
	return manifest, nil
}

func (node *Node) FetchBlock(ctx context.Context, peer Peer, session Session, digest string) ([]byte, error) {
	if !validDigest(digest) {
		return nil, fmt.Errorf("distnet: invalid block SHA-256")
	}
	var block []byte
	err := node.contentCall(ctx, peer, "/block", wireRequest{Session: session, Digest: digest}, func(response *http.Response) error {
		var err error
		block, err = readContent(response, MaxBlockBytes)
		if err != nil {
			return err
		}
		if sha(block) != digest {
			return ErrIntegrity
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return block, nil
}

func (node *Node) SendProgress(ctx context.Context, peer Peer, session Session, payload []byte) error {
	return node.sendEvent(ctx, peer, session, "/progress", payload)
}

func (node *Node) SendReceipt(ctx context.Context, peer Peer, session Session, payload []byte) error {
	return node.sendEvent(ctx, peer, session, "/receipt", payload)
}

func (node *Node) sendEvent(ctx context.Context, peer Peer, session Session, path string, payload []byte) error {
	if len(payload) > MaxEventBytes {
		return fmt.Errorf("distnet: event payload too large")
	}
	return node.contentCall(ctx, peer, path, wireRequest{Session: session, Payload: payload}, nil)
}

func (node *Node) contentCall(ctx context.Context, peer Peer, path string, request wireRequest, read func(*http.Response) error) error {
	addr, err := parsePeerAddr(peer)
	if err != nil {
		return err
	}
	authorized, ok := node.granted(peer.Pin, request.Session, addr.Addr())
	if !ok || authorized.Address != peer.Address {
		return ErrUnauthorized
	}
	return node.post(ctx, peer, path, request, read)
}

func readContent(response *http.Response, limit int) ([]byte, error) {
	if response.ContentLength <= 0 || response.ContentLength > int64(limit) {
		return nil, ErrIntegrity
	}
	data := make([]byte, int(response.ContentLength))
	if _, err := io.ReadFull(response.Body, data); err != nil {
		return nil, err
	}
	return data, nil
}

func readSigned(response *http.Response, limit int) (SignedManifest, error) {
	if response.ContentLength <= signedOverhead {
		return SignedManifest{}, ErrIntegrity
	}
	data, err := readContent(response, limit+signedOverhead)
	if err != nil {
		return SignedManifest{}, err
	}
	return SignedManifest{
		PublicKey: data[:ed25519.PublicKeySize:ed25519.PublicKeySize],
		Signature: data[ed25519.PublicKeySize:signedOverhead:signedOverhead],
		Bytes:     data[signedOverhead:],
	}, nil
}
