package game

import (
	"../engine/assets"
	"../engine/mathx"
	"../engine/scene"
	"../engine/systems"
)

// peerState is the host's record of one client's last reported position.
type peerState struct {
	id  string
	pos mathx.Vec3
}

// Multiplayer orchestrates hosting/joining, the 30 Hz position exchange and
// the RemotePlayer proxies. The host relays every client's position to all
// clients and renders proxies for them like any client. Wire encoding and
// validation live in systems.Network; this type only sees decoded values.
type Multiplayer struct {
	Scene     *scene.Scene
	Camera    *systems.Camera
	Resources *assets.ResourceManager

	// NewPeer overrides the PeerJS constructor (tests); nil uses the vendor global.
	NewPeer systems.PeerFactory

	network    *systems.Network
	connecting bool
	myID       string
	isHost     bool
	lastUpdate float64

	remotes     []*RemotePlayer
	remoteCount int
	stateStamp  int

	// Host-only: per-client positions and the reused outgoing STATE.
	peers     []*peerState
	peerCount int
	hostState *systems.NetState
}

// NewMultiplayer creates an idle orchestrator for the given scene and camera.
func NewMultiplayer(s *scene.Scene, camera *systems.Camera) *Multiplayer {
	mp := &Multiplayer{
		Scene:      s,
		Camera:     camera,
		Resources:  assets.NewResourceManager(),
		remotes:   make([]*RemotePlayer, systems.MaxNetPlayers),
		peers:     make([]*peerState, systems.MaxNetPeers),
		hostState: systems.NewNetState(),
	}
	return mp
}

// Init registers the host/join console commands.
func (mp *Multiplayer) Init() {
	c := systems.GlobalConsole
	c.RegisterCmd("host", func(args []string) string {
		mp.Host()
		return ""
	})
	c.RegisterCmd("join", func(args []string) string {
		if len(args) == 0 || args[0] == "" {
			return "Usage: join <hostId>"
		}
		mp.Join(args[0])
		return ""
	})
}

// IsConnected reports whether we are hosting or joined.
func (mp *Multiplayer) IsConnected() bool {
	return mp.network != nil
}

// IsHost reports whether this instance is the relay host.
func (mp *Multiplayer) IsHost() bool {
	return mp.isHost
}

// MyID returns our id as it appears in STATE packets ("" when offline).
func (mp *Multiplayer) MyID() string {
	return mp.myID
}

// RemoteCount returns the number of live remote proxies.
func (mp *Multiplayer) RemoteCount() int {
	return mp.remoteCount
}

// Remote returns the proxy for id, or nil.
func (mp *Multiplayer) Remote(id string) *RemotePlayer {
	for i := 0; i < mp.remoteCount; i++ {
		if mp.remotes[i].ID == id {
			return mp.remotes[i]
		}
	}
	return nil
}

func (mp *Multiplayer) newNetwork() *systems.Network {
	net := systems.NewNetwork()
	net.NewPeer = mp.NewPeer
	net.OnStateUpdate = func(state *systems.NetState) { mp.ApplyState(state) }
	net.OnPeerPosition = func(peerID string, pos *mathx.Vec3) { mp.OnPeerPosition(peerID, pos) }
	net.OnPeerDisconnect = func(peerID string) { mp.OnPeerDisconnect(peerID) }
	net.OnHostLost = func() { mp.onHostLost(net) }
	return net
}

// Host starts hosting and resolves to the shareable host id ("" on failure).
async func (mp *Multiplayer) Host() string {
	if mp.network != nil || mp.connecting {
		systems.GlobalConsole.Warn("[Multiplayer] Already hosting or connected")
		return ""
	}
	net := mp.newNetwork()
	mp.connecting = true
	hostID := await net.Host()
	mp.connecting = false
	if hostID == "" {
		net.Disconnect()
		return ""
	}
	mp.network = net
	mp.myID = HostPlayerID
	mp.isHost = true
	systems.GlobalConsole.Log("[Multiplayer] Hosting! Share this ID: " + hostID)
	return hostID
}

// Join connects to hostID and resolves to true once the channel is open.
async func (mp *Multiplayer) Join(hostID string) bool {
	if mp.network != nil || mp.connecting {
		systems.GlobalConsole.Warn("[Multiplayer] Already hosting or connected")
		return false
	}
	net := mp.newNetwork()
	mp.connecting = true
	ok := await net.Connect(hostID)
	mp.connecting = false
	if !ok {
		net.Disconnect()
		return false
	}
	mp.network = net
	mp.myID = net.PeerID()
	mp.isHost = false
	systems.GlobalConsole.Log("[Multiplayer] Joined! My ID: " + mp.myID)
	return true
}

// Disconnect leaves the session and removes every remote proxy.
func (mp *Multiplayer) Disconnect() {
	if mp.network == nil {
		return
	}
	mp.network.Disconnect()
	mp.reset()
	systems.GlobalConsole.Log("[Multiplayer] Disconnected")
}

// onHostLost ends a client session whose host went away, so the proxies stop
// and Host/Join work again.
func (mp *Multiplayer) onHostLost(net *systems.Network) {
	if mp.network != net {
		return
	}
	net.Disconnect()
	mp.reset()
	systems.GlobalConsole.Warn("[Multiplayer] Lost connection to host")
}

func (mp *Multiplayer) reset() {
	mp.network = nil
	for i := 0; i < mp.remoteCount; i++ {
		mp.remotes[i].Destroy()
		mp.remotes[i] = nil
	}
	mp.remoteCount = 0
	for i := 0; i < mp.peerCount; i++ {
		mp.peers[i] = nil
	}
	mp.peerCount = 0
	mp.myID = ""
	mp.isHost = false
	mp.lastUpdate = 0
}

// Update exchanges positions at NetUpdateIntervalMs and eases the proxies;
// dt is in seconds. Runs every frame, including while paused.
func (mp *Multiplayer) Update(dt float32) {
	mp.UpdateAt(dt, performance.now())
}

// UpdateAt is Update with an explicit clock (ms) for deterministic tests.
func (mp *Multiplayer) UpdateAt(dt float32, nowMs float64) {
	if mp.network != nil && nowMs-mp.lastUpdate >= NetUpdateIntervalMs {
		mp.lastUpdate = nowMs
		if mp.isHost {
			mp.broadcastState()
		} else {
			mp.sendPosition()
		}
	}
	for i := 0; i < mp.remoteCount; i++ {
		mp.remotes[i].Update(dt)
	}
}

func (mp *Multiplayer) broadcastState() {
	st := mp.hostState
	host := &st.Players[0]
	host.ID = HostPlayerID
	if mp.Camera != nil {
		host.Pos.Copy(&mp.Camera.Position)
	}
	st.Count = 1
	for i := 0; i < mp.peerCount && st.Count < len(st.Players); i++ {
		entry := &st.Players[st.Count]
		entry.ID = mp.peers[i].id
		entry.Pos.Copy(&mp.peers[i].pos)
		st.Count++
	}
	mp.network.BroadcastState(st)
	// The host renders proxies from the same state it just sent.
	mp.ApplyState(st)
}

func (mp *Multiplayer) sendPosition() {
	if mp.Camera != nil {
		mp.network.SendPosition(&mp.Camera.Position)
	}
}

// ApplyState consumes a decoded STATE: spawns proxies for new ids, retargets
// known ones and removes absent ones. Our own entry is skipped.
func (mp *Multiplayer) ApplyState(state *systems.NetState) {
	if state == nil {
		return
	}
	mp.stateStamp++
	for i := 0; i < state.Count; i++ {
		p := &state.Players[i]
		if p.ID == mp.myID {
			continue
		}
		remote := mp.Remote(p.ID)
		if remote == nil {
			systems.GlobalConsole.Log("[Multiplayer] New player: " + p.ID)
			remote = NewRemotePlayer(mp.Scene, mp.Resources, p.ID, &p.Pos)
			mp.addRemote(remote)
		}
		remote.Target.Copy(&p.Pos)
		remote.stamp = mp.stateStamp
	}
	for i := mp.remoteCount - 1; i >= 0; i-- {
		if mp.remotes[i].stamp != mp.stateStamp {
			systems.GlobalConsole.Log("[Multiplayer] Player left: " + mp.remotes[i].ID)
			mp.remotes[i].Destroy()
			mp.removeRemoteAt(i)
		}
	}
}

func (mp *Multiplayer) addRemote(rp *RemotePlayer) {
	if mp.remoteCount < len(mp.remotes) {
		mp.remotes[mp.remoteCount] = rp
	} else {
		mp.remotes = append(mp.remotes, rp)
	}
	mp.remoteCount++
}

func (mp *Multiplayer) removeRemoteAt(i int) {
	mp.remoteCount--
	mp.remotes[i] = mp.remotes[mp.remoteCount]
	mp.remotes[mp.remoteCount] = nil
}

// OnPeerPosition stores a client's decoded position for the next broadcast
// (host only). At most systems.MaxNetPeers clients are tracked.
func (mp *Multiplayer) OnPeerPosition(peerID string, pos *mathx.Vec3) {
	if pos == nil {
		return
	}
	ps := mp.peer(peerID)
	if ps == nil {
		if mp.peerCount >= systems.MaxNetPeers {
			return
		}
		ps = &peerState{id: peerID}
		if mp.peerCount < len(mp.peers) {
			mp.peers[mp.peerCount] = ps
		} else {
			mp.peers = append(mp.peers, ps)
		}
		mp.peerCount++
	}
	ps.pos.Copy(pos)
}

// OnPeerDisconnect forgets a client's position (host only).
func (mp *Multiplayer) OnPeerDisconnect(peerID string) {
	for i := 0; i < mp.peerCount; i++ {
		if mp.peers[i].id == peerID {
			mp.peerCount--
			mp.peers[i] = mp.peers[mp.peerCount]
			mp.peers[mp.peerCount] = nil
			return
		}
	}
}

func (mp *Multiplayer) peer(id string) *peerState {
	for i := 0; i < mp.peerCount; i++ {
		if mp.peers[i].id == id {
			return mp.peers[i]
		}
	}
	return nil
}

// PeerCount returns the number of clients whose position the host tracks.
func (mp *Multiplayer) PeerCount() int {
	return mp.peerCount
}
