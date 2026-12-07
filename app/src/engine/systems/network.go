package systems

import (
	"../mathx"
	"js:../../dependencies/peerjs.d.ts"
	"js:./interop.d.ts"
)

// Network message types carried in the PeerJS payload's "type" field.
const (
	NetMsgPosition = "POS"   // client -> host: own position
	NetMsgState    = "STATE" // host -> clients: all positions
)

// Network roles.
const (
	NetRoleNone = iota
	NetRoleHost
	NetRoleClient
)

// NetConnectTimeoutMs bounds how long Host and Connect wait for the session
// to come up, signalling server included.
const NetConnectTimeoutMs = 10000

// MaxNetPeers caps how many clients a host accepts; further connections are
// closed on arrival.
const MaxNetPeers = 7

// MaxNetPlayers caps the entries read from (and written to) one STATE
// message: the host plus MaxNetPeers clients.
const MaxNetPlayers = MaxNetPeers + 1

// maxNetIDLength bounds a player id read from the wire.
const maxNetIDLength = 64

// NetPlayer is one player entry of a STATE message.
type NetPlayer struct {
	ID  string
	Pos mathx.Vec3
}

// NetState is a decoded STATE message: Players[:Count] are valid. Its buffer
// holds MaxNetPlayers entries and is reused between messages.
type NetState struct {
	Players []NetPlayer
	Count   int
}

// NewNetState allocates a NetState with room for MaxNetPlayers entries.
func NewNetState() *NetState {
	return &NetState{Players: make([]NetPlayer, MaxNetPlayers)}
}

// PeerFactory constructs a PeerJS Peer from an options object. Injectable so
// tests can supply a fake transport; nil falls back to DefaultPeerFactory.
type PeerFactory func(options any) any

// DefaultPeerFactory instantiates window.Peer (exposed by the vendor bundle),
// or returns nil when PeerJS is not loaded.
func DefaultPeerFactory(options any) any {
	ctor := globalThis.Peer
	if ctor == nil {
		return nil
	}
	return Reflect.construct(ctor, []any{nil, options})
}

// newPeerOptions builds the Peer constructor options with the STUN servers.
func newPeerOptions() any {
	return map[string]any{
		"config": map[string]any{
			"iceServers": []any{
				map[string]any{"urls": "stun:stun.l.google.com:19302"},
				map[string]any{"urls": "stun:stun1.l.google.com:19302"},
			},
		},
	}
}

// deferred pairs a pending Promise with its resolve function.
type deferred struct {
	promise any
	resolve func(any)
}

func newDeferred() *deferred {
	d := &deferred{}
	d.promise = Reflect.construct(Promise, []any{func(res func(any), rej any) {
		d.resolve = res
	}})
	return d
}

// Network is the PeerJS wrapper for both the host and client roles. The host
// keeps one DataConnection per client and relays state; a client holds a
// single connection to the host. Incoming payloads are untrusted: Network
// validates and decodes them before any callback sees them.
type Network struct {
	Role int

	// OnStateUpdate receives the host's decoded STATE (client role). The
	// NetState is reused for the next message.
	OnStateUpdate func(state *NetState)
	// OnPeerPosition receives a client's decoded position (host role). The
	// vector is reused for the next message.
	OnPeerPosition func(peerID string, pos *mathx.Vec3)
	// OnPeerDisconnect fires when a client connection closes (host role).
	OnPeerDisconnect func(peerID string)
	// OnHostLost fires when an established connection to the host closes or
	// fails (client role). The peer is still alive: call Disconnect.
	OnHostLost func()

	// NewPeer overrides the Peer constructor (tests); nil uses DefaultPeerFactory.
	NewPeer PeerFactory

	peer           PeerClient
	hostConnection PeerDataConnection
	clients        []PeerDataConnection
	clientCount    int
	connectTimer   int
	// timeoutMs is the session timeout (NetConnectTimeoutMs; tests shorten it).
	timeoutMs int

	// Reused incoming decode targets.
	inState *NetState
	inPos   mathx.Vec3

	// Reused outgoing packets: POS {pos} and STATE {players: [{id, pos}]}.
	posPacket     map[string]any
	posArray      []float64
	statePacket   map[string]any
	statePlayers  any // JS array inside statePacket, reset in place per send
	stateEntries  []map[string]any
	stateEntryPos [][]float64
}

// NewNetwork creates an idle Network.
func NewNetwork() *Network {
	n := &Network{
		Role:          NetRoleNone,
		timeoutMs:     NetConnectTimeoutMs,
		clients:       make([]PeerDataConnection, MaxNetPeers),
		inState:       NewNetState(),
		posArray:      []float64{0, 0, 0},
		statePlayers:  []any{},
		stateEntries:  make([]map[string]any, MaxNetPlayers),
		stateEntryPos: make([][]float64, MaxNetPlayers),
	}
	n.posPacket = map[string]any{"type": NetMsgPosition, "payload": map[string]any{"pos": n.posArray}}
	n.statePacket = map[string]any{"type": NetMsgState, "payload": map[string]any{"players": n.statePlayers}}
	for i := 0; i < MaxNetPlayers; i++ {
		pos := []float64{0, 0, 0}
		n.stateEntryPos[i] = pos
		n.stateEntries[i] = map[string]any{"id": "", "pos": pos}
	}
	return n
}

func (n *Network) createPeer() PeerClient {
	factory := n.NewPeer
	if factory == nil {
		factory = DefaultPeerFactory
	}
	p, _ := factory(newPeerOptions()).(PeerClient)
	return p
}

// startTimeout arms the session timeout; onTimeout runs once it expires.
func (n *Network) startTimeout(onTimeout func()) {
	n.clearConnectTimer()
	n.connectTimer = setTimeout(func() {
		n.connectTimer = 0
		GlobalConsole.Error("[Network] Connection timed out")
		onTimeout()
	}, n.timeoutMs)
}

// Host opens a Peer and resolves to its id once the signalling server
// assigns one, or "" when the peer fails to open within NetConnectTimeoutMs.
async func (n *Network) Host() string {
	if n.peer != nil {
		GlobalConsole.Warn("[Network] Already connected")
		return ""
	}
	peer := n.createPeer()
	if peer == nil {
		GlobalConsole.Error("[Network] PeerJS is not available")
		return ""
	}
	n.Role = NetRoleHost
	n.peer = peer

	d := newDeferred()
	settled := false
	finish := func(id string) {
		if settled {
			return
		}
		settled = true
		n.clearConnectTimer()
		d.resolve(id)
	}
	n.startTimeout(func() { finish("") })
	peer.on("open", func(id string) {
		GlobalConsole.Log("[Network] Hosting. ID: " + id)
		finish(id)
	})
	peer.on("connection", func(conn PeerDataConnection) {
		n.handleClientConnection(conn)
	})
	peer.on("error", func(err any) {
		GlobalConsole.Error("[Network] Error: " + String(err))
		finish("")
	})
	id := await d.promise
	return id.(string)
}

// Connect opens a Peer and connects it to hostID; resolves to true once the
// data channel is open, false on error or after NetConnectTimeoutMs (counted
// from the call, so an unreachable signalling server also times out). Once
// connected, losing the host fires OnHostLost.
async func (n *Network) Connect(hostID string) bool {
	if n.peer != nil {
		GlobalConsole.Warn("[Network] Already connected")
		return false
	}
	peer := n.createPeer()
	if peer == nil {
		GlobalConsole.Error("[Network] PeerJS is not available")
		return false
	}
	n.Role = NetRoleClient
	n.peer = peer

	d := newDeferred()
	settled := false
	finish := func(ok bool) {
		if settled {
			return
		}
		settled = true
		n.clearConnectTimer()
		d.resolve(ok)
	}
	// failed ends a pending connect, or reports an established one as lost.
	failed := func(conn PeerDataConnection) {
		if !settled {
			finish(false)
			return
		}
		n.hostLost(conn)
	}
	n.startTimeout(func() { finish(false) })

	peer.on("open", func(id string) {
		if settled {
			return
		}
		GlobalConsole.Log("[Network] My ID: " + id)
		GlobalConsole.Log("[Network] Connecting to: " + hostID)
		conn := peer.connect(hostID, map[string]any{"reliable": true})
		n.hostConnection = conn

		conn.on("open", func() {
			GlobalConsole.Log("[Network] Connected!")
			finish(true)
		})
		conn.on("data", func(data any) {
			if n.hostConnection != conn {
				return
			}
			pkt, ok := data.(map[string]any)
			if !ok || pkt["type"] != NetMsgState {
				return
			}
			if n.OnStateUpdate != nil && DecodeState(pkt["payload"], n.inState) {
				n.OnStateUpdate(n.inState)
			}
		})
		conn.on("close", func() {
			GlobalConsole.Log("[Network] Disconnected")
			failed(conn)
		})
		conn.on("error", func(err any) {
			GlobalConsole.Error("[Network] Error: " + String(err))
			failed(conn)
		})
	})
	peer.on("error", func(err any) {
		GlobalConsole.Error("[Network] Error: " + String(err))
		finish(false)
	})
	ok := await d.promise
	return ok.(bool)
}

// hostLost drops an established host connection and notifies OnHostLost.
// Ignored when conn is no longer the current connection (e.g. after
// Disconnect closed it on purpose).
func (n *Network) hostLost(conn PeerDataConnection) {
	if n.hostConnection == nil || n.hostConnection != conn {
		return
	}
	n.hostConnection = nil
	GlobalConsole.Warn("[Network] Lost connection to host")
	if n.OnHostLost != nil {
		n.OnHostLost()
	}
}

func (n *Network) handleClientConnection(conn PeerDataConnection) {
	if n.clientCount >= MaxNetPeers {
		GlobalConsole.Warn("[Network] Session full, refusing: " + conn.peer)
		conn.close()
		return
	}
	GlobalConsole.Log("[Network] Player connected: " + conn.peer)

	if conn.open {
		n.addClient(conn)
	} else {
		conn.on("open", func() { n.addClient(conn) })
	}

	conn.on("data", func(data any) {
		if !n.hasClient(conn) {
			return
		}
		pkt, ok := data.(map[string]any)
		if !ok || pkt["type"] != NetMsgPosition {
			return
		}
		if n.OnPeerPosition != nil && DecodePosition(pkt["payload"], &n.inPos) {
			n.OnPeerPosition(conn.peer, &n.inPos)
		}
	})
	conn.on("close", func() {
		if !n.removeClient(conn) {
			return
		}
		GlobalConsole.Log("[Network] Player disconnected: " + conn.peer)
		if n.OnPeerDisconnect != nil {
			n.OnPeerDisconnect(conn.peer)
		}
	})
	conn.on("error", func(err any) {
		GlobalConsole.Error("[Network] Connection error: " + String(err))
	})
}

func (n *Network) hasClient(conn PeerDataConnection) bool {
	for i := 0; i < n.clientCount; i++ {
		if n.clients[i] == conn {
			return true
		}
	}
	return false
}

// addClient registers an open connection, or closes it when the session
// filled up while it was opening.
func (n *Network) addClient(conn PeerDataConnection) {
	if n.hasClient(conn) {
		return
	}
	if n.clientCount >= MaxNetPeers {
		GlobalConsole.Warn("[Network] Session full, refusing: " + conn.peer)
		conn.close()
		return
	}
	n.clients[n.clientCount] = conn
	n.clientCount++
	GlobalConsole.Log("[Network] Player ready: " + conn.peer)
}

// removeClient forgets conn and reports whether it was registered.
func (n *Network) removeClient(conn PeerDataConnection) bool {
	for i := 0; i < n.clientCount; i++ {
		if n.clients[i] == conn {
			n.clientCount--
			n.clients[i] = n.clients[n.clientCount]
			n.clients[n.clientCount] = nil
			return true
		}
	}
	return false
}

func (n *Network) clearConnectTimer() {
	if n.connectTimer != 0 {
		clearTimeout(n.connectTimer)
		n.connectTimer = 0
	}
}

// BroadcastState encodes state[:Count] (at most MaxNetPlayers entries) into
// the reused STATE packet and sends it to every open client (host only).
func (n *Network) BroadcastState(state *NetState) {
	if n.Role != NetRoleHost || state == nil {
		return
	}
	players := n.statePlayers
	players.length = 0
	count := min(state.Count, MaxNetPlayers)
	for i := 0; i < count; i++ {
		p := &state.Players[i]
		entry := n.stateEntries[i]
		entry["id"] = p.ID
		vec3ToArray(n.stateEntryPos[i], &p.Pos)
		players.push(entry)
	}
	for i := 0; i < n.clientCount; i++ {
		conn := n.clients[i]
		if conn.open {
			conn.send(n.statePacket)
		}
	}
}

// SendPosition sends pos to the host in the reused POS packet (client only).
func (n *Network) SendPosition(pos *mathx.Vec3) {
	if n.Role != NetRoleClient || pos == nil || n.hostConnection == nil || !n.hostConnection.open {
		return
	}
	vec3ToArray(n.posArray, pos)
	n.hostConnection.send(n.posPacket)
}

// Disconnect closes the host connection, destroys the peer and resets state.
// It never fires OnHostLost.
func (n *Network) Disconnect() {
	n.clearConnectTimer()
	if conn := n.hostConnection; conn != nil {
		n.hostConnection = nil
		conn.close()
	}
	if n.peer != nil {
		n.peer.destroy()
		n.peer = nil
	}
	for i := 0; i < n.clientCount; i++ {
		n.clients[i] = nil
	}
	n.clientCount = 0
	n.Role = NetRoleNone
}

// PeerID returns the local peer id, or "" when not connected.
func (n *Network) PeerID() string {
	if n.peer == nil {
		return ""
	}
	return n.peer.id
}

// IsConnected reports whether a Peer exists (hosting or joined).
func (n *Network) IsConnected() bool {
	return n.peer != nil
}

// ClientCount returns the number of ready client connections (host only).
func (n *Network) ClientCount() int {
	return n.clientCount
}

// ---------------------------------------------------------------------------
// Wire decoding: every incoming payload is untrusted.
// ---------------------------------------------------------------------------

// DecodePosition reads a POS payload ({pos: [x, y, z]}) into dst and reports
// whether it was valid.
func DecodePosition(payload any, dst *mathx.Vec3) bool {
	if payload == nil {
		return false
	}
	pos := payload.pos
	if !isVec3(pos) {
		return false
	}
	vec3FromAny(dst, pos)
	return true
}

// DecodeState reads a STATE payload ({players: [{id, pos}]}) into dst and
// reports whether its shape was valid. Entries with a missing, non-string,
// empty or over-long id or an invalid position are skipped; at most
// MaxNetPlayers entries are kept.
func DecodeState(payload any, dst *NetState) bool {
	dst.Count = 0
	if payload == nil {
		return false
	}
	players := payload.players
	if players == nil || Array.isArray(players) != true {
		return false
	}
	count := players.length.(int)
	for i := 0; i < count && dst.Count < MaxNetPlayers; i++ {
		p := players[i]
		if p == nil || !isVec3(p.pos) {
			continue
		}
		id, ok := p.id.(string)
		if !ok || id == "" || len(id) > maxNetIDLength {
			continue
		}
		entry := &dst.Players[dst.Count]
		entry.ID = id
		vec3FromAny(&entry.Pos, p.pos)
		dst.Count++
	}
	return true
}

// isVec3 reports whether v is a JS array-like holding at least three finite
// numbers.
func isVec3(v any) bool {
	switch a := v.(type) {
	case []float64:
		return len(a) >= 3 &&
			Number.isFinite(a[0]) == true &&
			Number.isFinite(a[1]) == true &&
			Number.isFinite(a[2]) == true
	case []float32:
		return len(a) >= 3 &&
			Number.isFinite(float64(a[0])) == true &&
			Number.isFinite(float64(a[1])) == true &&
			Number.isFinite(float64(a[2])) == true
	case []any:
		return len(a) >= 3 &&
			Number.isFinite(a[0]) == true &&
			Number.isFinite(a[1]) == true &&
			Number.isFinite(a[2]) == true
	}
	return false
}

// vec3FromAny writes a validated (see isVec3) array-like into dst.
func vec3FromAny(dst *mathx.Vec3, v any) {
	switch a := v.(type) {
	case []float64:
		dst.X = float32(a[0])
		dst.Y = float32(a[1])
		dst.Z = float32(a[2])
	case []float32:
		dst.X = a[0]
		dst.Y = a[1]
		dst.Z = a[2]
	case []any:
		dst.X = float32(a[0].(float64))
		dst.Y = float32(a[1].(float64))
		dst.Z = float32(a[2].(float64))
	}
}

// vec3ToArray writes v into a plain JS number array for serialisation.
func vec3ToArray(dst []float64, v *mathx.Vec3) {
	dst[0] = float64(v.X)
	dst[1] = float64(v.Y)
	dst[2] = float64(v.Z)
}
