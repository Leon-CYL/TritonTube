package web

import (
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

	conn, err := grpc.NewClient(
		addr,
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