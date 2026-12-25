package web

import (
	"errors"
	"fmt"
	"log"
	"tritontube/internal/proto"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func (ns *NetworkVideoContentService) getConnection(addr string) (*grpc.ClientConn, error) {
	ns.connMu.Lock()
	defer ns.connMu.Unlock()

	if ns.connectionsClosed {
		return nil, status.Error(codes.Unavailable, "storage connections closed")
	}

	if conn, exists := ns.connections[addr]; exists {
		return conn, nil
	}

	// Resolve the physical node hostname at each TCP dial. Docker may
	// reassign the previous IP to another replica while a node is offline.
	conn, err := grpc.NewClient(
		"passthrough:///"+addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(proto.MaxMessageSize),
			grpc.MaxCallSendMsgSize(proto.MaxMessageSize),
		),
	)

	if err != nil {
		return nil, err
	}

	ns.connections[addr] = conn

	return conn, nil
}

func (ns *NetworkVideoContentService) pruneConnections() {
	ns.mu.RLock()
	servers := ns.storageServers
	ns.mu.RUnlock()

	ns.connMu.Lock()

	obsolete := make(map[string]*grpc.ClientConn)

	for addr, conn := range ns.connections {
		if _, exists := servers[addr]; !exists {
			obsolete[addr] = conn
			delete(ns.connections, addr)
		}
	}

	ns.connMu.Unlock()

	for addr, conn := range obsolete {
		if err := conn.Close(); err != nil {
			log.Printf("Failed to close connection to %s: %v", addr, err)
		}
	}
}

func (ns *NetworkVideoContentService) Close() error {
	ns.connMu.Lock()

	if ns.connectionsClosed {
		ns.connMu.Unlock()
		return nil
	}

	ns.connectionsClosed = true
	connections := ns.connections
	ns.connections = nil

	ns.connMu.Unlock()

	var result error

	for addr, conn := range connections {
		if err := conn.Close(); err != nil {
			result = errors.Join(result, fmt.Errorf("close connection to %s: %w", addr, err))
		}
	}

	return result
}
