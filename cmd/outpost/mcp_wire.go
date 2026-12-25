package main

// Messages for MCP servers that run as a program on a node (node_mcp.go, controller_mcp.go). The controller
// picks one node and speaks only to that one. mcp.start and mcp.call carry secrets and people's data: neither
// side logs their bodies.

import (
	"encoding/json"
	"net/netip"
	"time"

	"outpost/internal/mcppkg"
)

// MCPSite is one place a program may connect to.
type MCPSite struct {
	Host   string       `json:"host"` // a name or an address
	Port   uint16       `json:"port"`
	Inside []netip.Addr `json:"inside,omitempty"` // addresses in the owner's network that an admin confirmed
}

// MCPInstall asks a node to work out what a package needs (Lock nil), or to install a checked list.
type MCPInstall struct {
	ID      string          `json:"id"`
	Program *mcppkg.Program `json:"program"` // without its settings: an install never sees a secret
	Before  time.Time       `json:"before"`  // only versions older than this
	Lock    *mcppkg.Lock    `json:"lock,omitempty"`
}

// MCPInstallStatus is the node's answer to an MCPInstall, once.
type MCPInstallStatus struct {
	ID      string `json:"id"`
	Error   string `json:"error,omitempty"`
	Detail  string `json:"detail,omitempty"`  // what npm or uv printed, on an error
	Tool    string `json:"tool,omitempty"`    // a tool Outpost could install to get further: node or uv
	Runtime string `json:"runtime,omitempty"` // what the list is for
	File    []byte `json:"file,omitempty"`    // the list, when it was worked out
	Bytes   int64  `json:"bytes,omitempty"`   // size on disk, when it was installed
}

// MCPStart starts an installed program.
type MCPStart struct {
	RunID string            `json:"run_id"`
	Lock  string            `json:"lock"` // Lock.ID()
	Args  []string          `json:"args,omitempty"`
	Env   map[string]string `json:"env,omitempty"`
	Sites []MCPSite         `json:"sites,omitempty"`
	Never []netip.Addr      `json:"never,omitempty"` // the cluster's own addresses
}

// MCPStarted answers an MCPStart.
type MCPStarted struct {
	RunID string `json:"run_id"`
	Error string `json:"error,omitempty"`
	Busy  bool   `json:"busy,omitempty"` // with Error: the node could start none now (no room, paused, still checking) and did not try the program (older nodes say so for no room, or never)
}

// MCPCall hands a program one JSON-RPC message; MCPReply brings its answer.
type MCPCall struct {
	RunID  string          `json:"run_id"`
	CallID string          `json:"call_id"`
	Msg    json.RawMessage `json:"msg"`
	Cancel bool            `json:"cancel,omitempty"` // forget this call instead
}

type MCPReply struct {
	RunID  string          `json:"run_id"`
	CallID string          `json:"call_id"`
	Msg    json.RawMessage `json:"msg,omitempty"`
	Error  string          `json:"error,omitempty"`
	Gone   bool            `json:"gone,omitempty"` // this run does not exist: the message reached no program
}

// MCPStop ends a run, or all of them when RunID is empty.
type MCPStop struct {
	RunID string `json:"run_id,omitempty"`
}

// MCPExit says that a run is over.
type MCPExit struct {
	RunID   string   `json:"run_id"`
	Reason  string   `json:"reason,omitempty"` // "" when it was idle or was told to stop
	Stderr  string   `json:"stderr,omitempty"` // only when it ended by itself or over a limit
	Blocked []string `json:"blocked,omitempty"`
	Own     bool     `json:"own,omitempty"` // the program's own doing: it ended, or went over a limit
}

// MCPKeep lists every installed program that is still wanted on the node; the others are deleted.
type MCPKeep struct {
	Locks []string `json:"locks"`
}
