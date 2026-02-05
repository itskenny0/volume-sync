package main

import (
	"encoding/json"
	"log"
	"net"
	"sync"
	"time"
)

const (
	broadcastPort   = 52718
	maxDatagramSize = 1024
)

// VolumeMessage is the network protocol message
type VolumeMessage struct {
	Type   string `json:"type"`
	Volume int    `json:"volume"` // 0-100
	Sender string `json:"sender"`
	Seq    uint64 `json:"seq"`
}

// Network handles UDP broadcast communication
type Network struct {
	instanceID string
	seq        uint64
	seqMu      sync.Mutex

	listenConn *net.UDPConn

	// Track last seen sequence per sender for deduplication
	lastSeq   map[string]uint64
	lastSeqMu sync.Mutex

	onVolumeReceived func(volume int)
}

// NewNetwork creates a new network handler
func NewNetwork(instanceID string, onVolumeReceived func(volume int)) (*Network, error) {
	// Listen on all interfaces for broadcast packets
	listenAddr := &net.UDPAddr{
		IP:   net.IPv4zero,
		Port: broadcastPort,
	}

	listenConn, err := net.ListenUDP("udp4", listenAddr)
	if err != nil {
		return nil, err
	}

	listenConn.SetReadBuffer(maxDatagramSize * 10)

	log.Printf("Listening for broadcasts on port %d", broadcastPort)

	return &Network{
		instanceID:       instanceID,
		listenConn:       listenConn,
		lastSeq:          make(map[string]uint64),
		onVolumeReceived: onVolumeReceived,
	}, nil
}

// getBroadcastAddresses returns all broadcast addresses for local interfaces
func getBroadcastAddresses() []net.IP {
	var addrs []net.IP

	interfaces, err := net.Interfaces()
	if err != nil {
		log.Printf("Failed to get interfaces: %v", err)
		// Fallback to general broadcast
		return []net.IP{net.IPv4bcast}
	}

	for _, iface := range interfaces {
		// Skip loopback and down interfaces
		if iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagUp == 0 {
			continue
		}

		ifAddrs, err := iface.Addrs()
		if err != nil {
			continue
		}

		for _, addr := range ifAddrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}

			ip := ipNet.IP.To4()
			if ip == nil {
				continue // Skip IPv6
			}

			// Calculate broadcast address: IP | ^mask
			mask := ipNet.Mask
			broadcast := make(net.IP, 4)
			for i := 0; i < 4; i++ {
				broadcast[i] = ip[i] | ^mask[i]
			}

			log.Printf("Found broadcast address: %s (interface: %s)", broadcast, iface.Name)
			addrs = append(addrs, broadcast)
		}
	}

	if len(addrs) == 0 {
		addrs = append(addrs, net.IPv4bcast)
	}

	return addrs
}

// BroadcastVolume sends volume to all peers (with reliability retransmissions)
func (n *Network) BroadcastVolume(volume int) {
	n.seqMu.Lock()
	n.seq++
	seq := n.seq
	n.seqMu.Unlock()

	msg := VolumeMessage{
		Type:   "volume_sync",
		Volume: volume,
		Sender: n.instanceID,
		Seq:    seq,
	}

	data, err := json.Marshal(msg)
	if err != nil {
		log.Printf("Failed to marshal message: %v", err)
		return
	}

	log.Printf("BROADCASTING volume=%d seq=%d", volume, seq)

	// Send 3 times with 50ms spacing for reliability
	for i := 0; i < 3; i++ {
		n.sendBroadcast(data)
		if i < 2 {
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func (n *Network) sendBroadcast(data []byte) {
	broadcastAddrs := getBroadcastAddresses()

	for _, broadcastIP := range broadcastAddrs {
		destAddr := &net.UDPAddr{
			IP:   broadcastIP,
			Port: broadcastPort,
		}

		conn, err := net.DialUDP("udp4", nil, destAddr)
		if err != nil {
			log.Printf("Failed to dial %s: %v", broadcastIP, err)
			continue
		}

		_, err = conn.Write(data)
		if err != nil {
			log.Printf("Failed to send to %s: %v", broadcastIP, err)
		}
		conn.Close()
	}
}

// StartReceiving listens for incoming volume messages
func (n *Network) StartReceiving() {
	log.Printf("Starting network receiver")
	buf := make([]byte, maxDatagramSize)

	for {
		numBytes, src, err := n.listenConn.ReadFromUDP(buf)
		if err != nil {
			// Check if connection was closed (shutdown)
			if opErr, ok := err.(*net.OpError); ok && opErr.Err.Error() == "use of closed network connection" {
				return
			}
			log.Printf("Read error: %v", err)
			continue
		}

		log.Printf("RECEIVED packet from %s: %s", src, string(buf[:numBytes]))

		var msg VolumeMessage
		if err := json.Unmarshal(buf[:numBytes], &msg); err != nil {
			log.Printf("Failed to unmarshal: %v", err)
			continue // Ignore malformed messages
		}

		// Ignore our own messages
		if msg.Sender == n.instanceID {
			log.Printf("Ignoring own message")
			continue
		}

		// Ignore if we've already seen this or newer from this sender
		n.lastSeqMu.Lock()
		lastSeq, exists := n.lastSeq[msg.Sender]
		if exists && msg.Seq <= lastSeq {
			n.lastSeqMu.Unlock()
			log.Printf("Ignoring duplicate seq=%d (last=%d)", msg.Seq, lastSeq)
			continue
		}
		n.lastSeq[msg.Sender] = msg.Seq
		n.lastSeqMu.Unlock()

		// Process the volume change
		if msg.Type == "volume_sync" && n.onVolumeReceived != nil {
			log.Printf("Processing volume change to %d%%", msg.Volume)
			n.onVolumeReceived(msg.Volume)
		}
	}
}

// StartHeartbeat sends current volume periodically
func (n *Network) StartHeartbeat(getVolume func() int) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		volume := getVolume()
		if volume >= 0 {
			n.BroadcastVolume(volume)
		}
	}
}

// Close shuts down the network
func (n *Network) Close() {
	if n.listenConn != nil {
		n.listenConn.Close()
	}
}
