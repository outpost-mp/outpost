package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"outpost/transfer"
)

// LinkTestArgs asks a node to measure its link to another node's peer server (node.ask "link.test").
type LinkTestArgs struct {
	Addr        string `json:"addr"`        // the other node's peer server, host:port
	Fingerprint string `json:"fingerprint"` // its pinned certificate
	Token       string `json:"token"`       // a short-lived grant the controller placed on that node
	Bytes       int64  `json:"bytes"`       // size of the bulk download
}

const linkTestTimeout = 30 * time.Second

func (n *Node) answerLinkTest(raw json.RawMessage) (any, error) {
	var a LinkTestArgs
	if json.Unmarshal(raw, &a) != nil {
		return nil, errors.New("bad link test request")
	}
	if _, _, err := net.SplitHostPort(a.Addr); err != nil || len(a.Fingerprint) != 64 || a.Token == "" {
		return nil, errors.New("bad link test request")
	}
	a.Bytes = min(max(a.Bytes, 1<<20), 64<<20)
	ctx, cancel := context.WithTimeout(context.Background(), linkTestTimeout)
	defer cancel()
	return transfer.MeasureLink(ctx, a.Addr, a.Fingerprint, a.Token, a.Bytes)
}
