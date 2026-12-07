package systems

import (
	"math"
	"testing"

	"../mathx"
	"js:../../dependencies/peerjs.d.ts"
)

// fakeConn mimics the PeerJS DataConnection surface used by Network.
type fakeConn struct {
	peer     string
	open     bool
	closed   bool
	handlers map[string]any
	sent     []any
}

func newFakeConn(peer string, open bool) *fakeConn {
	return &fakeConn{peer: peer, open: open, handlers: map[string]any{}, sent: make([]any, 0)}
}

func (c *fakeConn) on(event string, handler any) { c.handlers[event] = handler }
func (c *fakeConn) send(data any)                { c.sent = append(c.sent, data) }
func (c *fakeConn) close()                       { c.closed = true }

func callHandler(h any, arg any) {
	switch fn := h.(type) {
	case func():
		fn()
	case func(any):
		fn(arg)
	case func(string):
		fn(arg.(string))
	case func(PeerDataConnection):
		fn(arg.(PeerDataConnection))
	}
}

func (c *fakeConn) emit(event string, arg any) {
	if h := c.handlers[event]; h != nil {
		callHandler(h, arg)
	}
}

// fakePeer mimics the PeerJS Peer surface used by Network.
type fakePeer struct {
	id        string
	destroyed bool
	handlers  map[string]any
	options   any
	outgoing  []*fakeConn
}

func newFakePeer() *fakePeer {
	return &fakePeer{handlers: map[string]any{}, outgoing: make([]*fakeConn, 0)}
}

func (p *fakePeer) on(event string, handler any) { p.handlers[event] = handler }
func (p *fakePeer) destroy()                     { p.destroyed = true }

func (p *fakePeer) connect(peerID string, options any) any {
	c := newFakeConn(peerID, false)
	p.outgoing = append(p.outgoing, c)
	return c
}

func (p *fakePeer) emit(event string, arg any) {
	if h := p.handlers[event]; h != nil {
		callHandler(h, arg)
	}
}

func (p *fakePeer) factory() PeerFactory {
	return func(options any) any {
		p.options = options
		return p
	}
}

func TestNetworkIdleDefaults(t *testing.T) {
	n := NewNetwork()
	if n.Role != NetRoleNone || n.IsConnected() || n.PeerID() != "" || n.ClientCount() != 0 {
		t.Error("new network must be idle")
	}
	// No-ops without a connection.
	n.BroadcastState(NewNetState())
	n.SendPosition(&mathx.Vec3{})
	n.Disconnect()
}

// hostWithPeer starts hosting on a fake peer and opens it.
async func hostWithPeer(t *testing.T) (*Network, *fakePeer) {
	n := NewNetwork()
	fp := newFakePeer()
	n.NewPeer = fp.factory()
	pending := n.Host()
	fp.id = "host-1"
	fp.emit("open", "host-1")
	if id := await pending; id != "host-1" {
		t.Fatalf("host setup failed: %q", id)
	}
	return n, fp
}

// joinWithPeer connects to "host-1" on a fake peer and opens the channel.
async func joinWithPeer(t *testing.T) (*Network, *fakePeer, *fakeConn) {
	n := NewNetwork()
	fp := newFakePeer()
	n.NewPeer = fp.factory()
	pending := n.Connect("host-1")
	fp.id = "client-x"
	fp.emit("open", "client-x")
	conn := fp.outgoing[0]
	conn.open = true
	conn.emit("open", nil)
	if ok := await pending; !ok {
		t.Fatal("join setup failed")
	}
	return n, fp, conn
}

async func TestNetworkHostResolvesWhenPeerOpens(t *testing.T) {
	n := NewNetwork()
	fp := newFakePeer()
	n.NewPeer = fp.factory()

	pending := n.Host()
	if n.Role != NetRoleHost || !n.IsConnected() {
		t.Fatal("Host must adopt the host role before the peer opens")
	}
	if n.connectTimer == 0 {
		t.Error("Host must arm the timeout")
	}
	if fp.options == nil || fp.options.config == nil || fp.options.config.iceServers.length != 2 {
		t.Error("Peer must be constructed with the ICE config")
	}

	fp.id = "host-1"
	fp.emit("open", "host-1")
	id := await pending
	if id != "host-1" || n.PeerID() != "host-1" || n.connectTimer != 0 {
		t.Errorf("expected host id 'host-1' and a cleared timer, got %q / %q", id, n.PeerID())
	}

	// A second Host() call is rejected.
	again := await n.Host()
	if again != "" {
		t.Error("Host while connected must resolve to empty id")
	}
}

async func TestNetworkHostResolvesEmptyOnError(t *testing.T) {
	n := NewNetwork()
	fp := newFakePeer()
	n.NewPeer = fp.factory()

	pending := n.Host()
	fp.emit("error", "boom")
	if id := await pending; id != "" || n.connectTimer != 0 {
		t.Errorf("expected empty id and a cleared timer on error, got %q", id)
	}
}

async func TestNetworkHostTimesOutWhenPeerNeverOpens(t *testing.T) {
	n := NewNetwork()
	n.timeoutMs = 1
	n.NewPeer = newFakePeer().factory()
	if id := await n.Host(); id != "" {
		t.Errorf("unreachable signalling server must time out, got %q", id)
	}
}

func TestNetworkHostWithoutPeerJS(t *testing.T) {
	n := NewNetwork()
	n.NewPeer = func(options any) any { return nil }
	n.Host()
	if n.Role != NetRoleNone || n.IsConnected() {
		t.Error("missing PeerJS must leave the network idle")
	}
}

async func TestNetworkHostRelaysPositionsAndBroadcasts(t *testing.T) {
	n, fp := await hostWithPeer(t)

	gotPeer := ""
	var gotPos mathx.Vec3
	calls := 0
	n.OnPeerPosition = func(peerID string, pos *mathx.Vec3) {
		gotPeer = peerID
		gotPos.Copy(pos)
		calls++
	}
	disconnected := ""
	n.OnPeerDisconnect = func(peerID string) { disconnected = peerID }

	// One client already open, one that opens later.
	c1 := newFakeConn("client-a", true)
	c2 := newFakeConn("client-b", false)
	fp.emit("connection", c1)
	fp.emit("connection", c2)
	if n.ClientCount() != 1 {
		t.Fatalf("expected 1 ready client, got %d", n.ClientCount())
	}

	// Data from a connection that has not opened yet is ignored.
	c2.emit("data", map[string]any{"type": NetMsgPosition, "payload": map[string]any{"pos": []float64{1, 2, 3}}})
	if calls != 0 {
		t.Error("data from an unopened connection must be ignored")
	}

	c2.open = true
	c2.emit("open", nil)
	c2.emit("open", nil) // duplicate open must not double-register
	if n.ClientCount() != 2 {
		t.Fatalf("expected 2 ready clients, got %d", n.ClientCount())
	}

	// Position packets are decoded and routed; other types and invalid
	// payloads are ignored.
	c1.emit("data", map[string]any{"type": NetMsgState, "payload": 1})
	c1.emit("data", map[string]any{"type": NetMsgPosition, "payload": map[string]any{"pos": []float64{1}}})
	c1.emit("data", "garbage")
	if calls != 0 {
		t.Error("STATE packets and invalid POS payloads must be ignored on the host")
	}
	c1.emit("data", map[string]any{"type": NetMsgPosition, "payload": map[string]any{"pos": []float64{1, 2, 3}}})
	if calls != 1 || gotPeer != "client-a" || gotPos.X != 1 || gotPos.Y != 2 || gotPos.Z != 3 {
		t.Error("POS payload not decoded into OnPeerPosition")
	}

	// Broadcast only reaches open connections.
	c2.open = false
	state := NewNetState()
	state.Players[0].ID = "host"
	state.Players[0].Pos.Set(4, 5, 6)
	state.Players[1].ID = "client-a"
	state.Players[1].Pos.Set(1, 2, 3)
	state.Count = 2
	n.BroadcastState(state)
	if len(c1.sent) != 1 || len(c2.sent) != 0 {
		t.Fatalf("broadcast reached %d/%d connections", len(c1.sent), len(c2.sent))
	}
	pkt := c1.sent[0].(map[string]any)
	players := pkt["payload"].players
	if pkt["type"] != NetMsgState || players.length != 2 {
		t.Fatal("broadcast must send a STATE message with every player")
	}
	if players[0].id != "host" || players[0].pos[0] != 4 || players[0].pos[2] != 6 || players[1].id != "client-a" || players[1].pos[1] != 2 {
		t.Error("STATE entries must carry id and position")
	}

	// The packet is reused: the next broadcast rewrites the one already sent.
	state.Count = 1
	state.Players[0].Pos.Set(7, 5, 6)
	n.BroadcastState(state)
	if len(c1.sent) != 2 || players.length != 1 || players[0].pos[0] != 7 {
		t.Error("broadcast must reuse the STATE packet in place")
	}

	// Close removes the client and notifies.
	c1.emit("close", nil)
	if n.ClientCount() != 1 || disconnected != "client-a" {
		t.Error("closed client must be removed and reported")
	}

	n.Disconnect()
	if !fp.destroyed || n.IsConnected() || n.ClientCount() != 0 || n.Role != NetRoleNone {
		t.Error("Disconnect must destroy the peer and reset state")
	}
}

async func TestNetworkHostRefusesClientsBeyondCap(t *testing.T) {
	n, fp := await hostWithPeer(t)
	disconnects := 0
	n.OnPeerDisconnect = func(peerID string) { disconnects++ }

	for i := 0; i < MaxNetPeers; i++ {
		fp.emit("connection", newFakeConn("client-"+String(i), true))
	}
	if n.ClientCount() != MaxNetPeers {
		t.Fatalf("expected %d clients, got %d", MaxNetPeers, n.ClientCount())
	}

	extra := newFakeConn("extra", true)
	fp.emit("connection", extra)
	if n.ClientCount() != MaxNetPeers || !extra.closed {
		t.Error("a full session must close further connections")
	}
	extra.emit("close", nil)
	if disconnects != 0 {
		t.Error("a refused connection must not be reported as a disconnect")
	}

	// A connection accepted while not full but opened after it filled up.
	n2, fp2 := await hostWithPeer(t)
	late := newFakeConn("late", false)
	fp2.emit("connection", late)
	for i := 0; i < MaxNetPeers; i++ {
		fp2.emit("connection", newFakeConn("client-"+String(i), true))
	}
	late.open = true
	late.emit("open", nil)
	if n2.ClientCount() != MaxNetPeers || !late.closed {
		t.Error("a connection that opens into a full session must be closed")
	}
}

async func TestNetworkClientConnectsAndSendsPositions(t *testing.T) {
	n := NewNetwork()
	fp := newFakePeer()
	n.NewPeer = fp.factory()

	var gotState *NetState
	n.OnStateUpdate = func(state *NetState) { gotState = state }

	pending := n.Connect("host-1")
	if n.Role != NetRoleClient {
		t.Fatal("Connect must adopt the client role")
	}
	fp.id = "client-x"
	fp.emit("open", "client-x")
	if len(fp.outgoing) != 1 || fp.outgoing[0].peer != "host-1" {
		t.Fatal("peer open must connect to the host id")
	}
	conn := fp.outgoing[0]

	// Not open yet: sends are dropped.
	pos := mathx.Vec3{X: 1, Y: 2, Z: 3}
	n.SendPosition(&pos)
	if len(conn.sent) != 0 {
		t.Error("SendPosition before open must be dropped")
	}

	conn.open = true
	conn.emit("open", nil)
	ok := await pending
	if !ok || n.PeerID() != "client-x" {
		t.Fatalf("expected connect to resolve true, got %v", ok)
	}

	n.SendPosition(&pos)
	if len(conn.sent) != 1 {
		t.Fatalf("expected 1 sent packet, got %d", len(conn.sent))
	}
	posPkt := conn.sent[0].(map[string]any)
	sentPos := posPkt["payload"].pos
	if posPkt["type"] != NetMsgPosition || sentPos.length != 3 || sentPos[0] != 1 || sentPos[1] != 2 || sentPos[2] != 3 {
		t.Error("SendPosition must send a POS message with the position")
	}
	pos.X = 8
	n.SendPosition(&pos)
	if len(conn.sent) != 2 || sentPos[0] != 8 {
		t.Error("SendPosition must reuse the POS packet in place")
	}

	// Broadcast is host-only.
	n.BroadcastState(NewNetState())
	if len(conn.sent) != 2 {
		t.Error("BroadcastState must be ignored on a client")
	}

	// Incoming STATE is decoded and routed; other types ignored.
	conn.emit("data", map[string]any{"type": NetMsgPosition, "payload": 1})
	conn.emit("data", map[string]any{"type": NetMsgState, "payload": map[string]any{"players": "nope"}})
	if gotState != nil {
		t.Error("POS packets and malformed STATE must be ignored on the client")
	}
	conn.emit("data", map[string]any{"type": NetMsgState, "payload": map[string]any{"players": []any{
		map[string]any{"id": "host", "pos": []float64{1, 2, 3}},
	}}})
	if gotState == nil || gotState.Count != 1 || gotState.Players[0].ID != "host" || gotState.Players[0].Pos.Y != 2 {
		t.Error("STATE payload not decoded into OnStateUpdate")
	}

	n.Disconnect()
	if !conn.closed || !fp.destroyed || n.IsConnected() {
		t.Error("Disconnect must close the host connection and destroy the peer")
	}
}

async func TestNetworkClientConnectFailsOnError(t *testing.T) {
	n := NewNetwork()
	fp := newFakePeer()
	n.NewPeer = fp.factory()

	pending := n.Connect("host-1")
	if n.connectTimer == 0 {
		t.Fatal("Connect must arm the timeout before the peer opens")
	}
	fp.emit("open", "client-x")
	conn := fp.outgoing[0]
	conn.emit("error", "refused")
	conn.emit("open", nil) // late open must not flip the settled result
	if ok := await pending; ok {
		t.Error("connection error must resolve false")
	}
	if n.connectTimer != 0 {
		t.Error("settling must clear the timeout")
	}

	// Peer-level error while connecting (e.g. peer-unavailable) also fails
	// and clears the timeout.
	n2 := NewNetwork()
	fp2 := newFakePeer()
	n2.NewPeer = fp2.factory()
	pending2 := n2.Connect("host-1")
	fp2.emit("open", "client-x")
	fp2.emit("error", "peer-unavailable")
	if ok := await pending2; ok || n2.connectTimer != 0 {
		t.Error("peer error must resolve false and clear the timeout")
	}

	// The channel closing before it opened fails the connect.
	n3 := NewNetwork()
	fp3 := newFakePeer()
	n3.NewPeer = fp3.factory()
	pending3 := n3.Connect("host-1")
	fp3.emit("open", "client-x")
	fp3.outgoing[0].emit("close", nil)
	if ok := await pending3; ok {
		t.Error("a channel closed before opening must resolve false")
	}

	// Disconnect while pending clears the timeout too.
	n4 := NewNetwork()
	fp4 := newFakePeer()
	n4.NewPeer = fp4.factory()
	n4.Connect("host-1")
	fp4.emit("open", "client-x")
	n4.Disconnect()
	if n4.connectTimer != 0 || !fp4.destroyed {
		t.Error("Disconnect while connecting must clear the timeout")
	}
}

async func TestNetworkClientTimesOutWhenPeerNeverOpens(t *testing.T) {
	n := NewNetwork()
	n.timeoutMs = 1
	fp := newFakePeer()
	n.NewPeer = fp.factory()
	if ok := await n.Connect("host-1"); ok {
		t.Error("unreachable signalling server must time out")
	}
	// A late open after the timeout must not start a connection.
	fp.emit("open", "client-x")
	if len(fp.outgoing) != 0 {
		t.Error("peer opening after the timeout must not connect")
	}
}

async func TestNetworkClientReportsHostLost(t *testing.T) {
	n, _, conn := await joinWithPeer(t)
	lost := 0
	n.OnHostLost = func() { lost++ }

	conn.emit("close", nil)
	conn.emit("close", nil)
	if lost != 1 {
		t.Fatalf("host close must fire OnHostLost once, got %d", lost)
	}
	conn.emit("data", map[string]any{"type": NetMsgState, "payload": map[string]any{"players": []any{}}})
	n.Disconnect()

	// A channel error after connecting also counts as losing the host.
	n2, _, conn2 := await joinWithPeer(t)
	lost2 := 0
	n2.OnHostLost = func() { lost2++ }
	conn2.emit("error", "ice failed")
	if lost2 != 1 {
		t.Error("host channel error must fire OnHostLost")
	}

	// A deliberate Disconnect never reports the host as lost.
	n3, _, conn3 := await joinWithPeer(t)
	lost3 := 0
	n3.OnHostLost = func() { lost3++ }
	n3.Disconnect()
	conn3.emit("close", nil)
	if lost3 != 0 {
		t.Error("Disconnect must not fire OnHostLost")
	}
}

// ---------------------------------------------------------------------------
// Wire decoding
// ---------------------------------------------------------------------------

func TestIsVec3(t *testing.T) {
	if !isVec3([]float64{1, 2, 3}) || !isVec3([]float32{1, 2, 3}) || !isVec3([]any{1, 2, 3, 4}) {
		t.Error("numeric array-likes of length >= 3 must validate")
	}
	if isVec3(nil) || isVec3([]float64{1, 2}) || isVec3("abc") || isVec3(42) {
		t.Error("short, non-array or non-numeric values must be rejected")
	}
	var nan any = math.NaN()
	if isVec3([]any{1, nan, 3}) || isVec3([]any{1, "2", 3}) || isVec3([]any{nil, 2, 3}) {
		t.Error("non-finite or non-number components must be rejected")
	}

	v := mathx.Vec3{}
	vec3FromAny(&v, []float64{1.5, -2, 3})
	if v.X != 1.5 || v.Y != -2 || v.Z != 3 {
		t.Errorf("vec3FromAny = %v", v)
	}
	out := []float64{0, 0, 0}
	vec3ToArray(out, &v)
	if out[0] != 1.5 || out[1] != -2 || out[2] != 3 {
		t.Errorf("vec3ToArray = %v", out)
	}
}

func TestDecodePosition(t *testing.T) {
	var v mathx.Vec3
	if DecodePosition(nil, &v) || DecodePosition(1, &v) || DecodePosition(map[string]any{"pos": []float64{1, 2}}, &v) {
		t.Error("missing or malformed positions must be rejected")
	}
	if !DecodePosition(map[string]any{"pos": []any{4, 5, 6}, "rot": "ignored"}, &v) || v.X != 4 || v.Z != 6 {
		t.Error("valid position must decode")
	}
}

func TestDecodeState(t *testing.T) {
	s := NewNetState()
	if DecodeState(nil, s) || DecodeState(map[string]any{"players": "nope"}, s) || DecodeState(1, s) {
		t.Error("malformed STATE must be rejected")
	}

	ok := DecodeState(map[string]any{"players": []any{
		map[string]any{"id": "a", "pos": []float64{1, 2, 3}},
		map[string]any{"id": "bad", "pos": []float64{1}},
		map[string]any{"pos": []float64{1, 2, 3}},
		map[string]any{"id": 42, "pos": []float64{1, 2, 3}},
		map[string]any{"id": "", "pos": []float64{1, 2, 3}},
		map[string]any{"id": "0123456789012345678901234567890123456789012345678901234567890123456789", "pos": []float64{1, 2, 3}},
		nil,
		map[string]any{"id": "b", "pos": []any{7, 8, 9}},
	}}, s)
	if !ok || s.Count != 2 || s.Players[0].ID != "a" || s.Players[1].ID != "b" || s.Players[1].Pos.Z != 9 {
		t.Errorf("expected entries a and b only, got %d", s.Count)
	}

	// At most MaxNetPlayers entries are kept.
	many := []any{}
	for i := 0; i < MaxNetPlayers+5; i++ {
		many = append(many, map[string]any{"id": "p" + String(i), "pos": []float64{0, 0, 0}})
	}
	if !DecodeState(map[string]any{"players": many}, s) || s.Count != MaxNetPlayers {
		t.Errorf("STATE must be capped at %d entries, got %d", MaxNetPlayers, s.Count)
	}

	// A later invalid message leaves Count at zero.
	DecodeState(nil, s)
	if s.Count != 0 {
		t.Error("rejected STATE must reset Count")
	}
}
