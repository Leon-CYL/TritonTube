package web

import "testing"

func TestGenerateVirtualNodes(t *testing.T) {
	addr := "node-a:9001"
	nodes := generateVirtualNodes(addr)

	if len(nodes) != 32 {
		t.Fatalf("expected 32 virtual nodes, got %d", len(nodes))
	}

	seen := make(map[uint64]bool)

	for _, node := range nodes {
		if node.addr != addr {
			t.Fatalf("incorrect physical address: %s", node.addr)
		}

		if seen[node.hash] {
			t.Fatalf("duplicate hash: %d", node.hash)
		}

		seen[node.hash] = true
	}
}

func TestBuildHashRing(t *testing.T) {
	servers := map[string]struct{}{
		"node-a": {},
		"node-b": {},
		"node-c": {},
	}

	ring := buildHashRing(servers)

	if len(ring) != 96 {
		t.Fatalf("expected 96 virtual nodes, got %d", len(ring))
	}

	counts := make(map[string]int)

	for i, node := range ring {
		counts[node.addr]++

		if i > 0 && ring[i-1].hash > node.hash {
			t.Fatal("hash ring is not sorted")
		}
	}

	for addr := range servers {
		if counts[addr] != 32 {
			t.Fatalf("%s has %d virtual nodes", addr, counts[addr])
		}
	}
}

func TestFindReplicas(t *testing.T) {
	ns := NewNetworkVideoContentService([]string{"node-a", "node-b", "node-c", "node-d"})

	key := "video1/segment001.ts"

	replicas, err := ns.FindReplicas(key)
	if err != nil {
		t.Fatal(err)
	}

	if len(replicas) != replicationFactor {
		t.Fatalf("expected %d replicas, got %d", replicationFactor, len(replicas))
	}

	seen := make(map[string]struct{})

	for _, addr := range replicas {
		if _, exists := seen[addr]; exists {
			t.Fatalf("duplicate physical node: %s", addr)
		}
		seen[addr] = struct{}{}
	}

	if replicas[0] != ns.FindStorageAddr(key) {
		t.Fatal("primary placement changed")
	}
}

func TestFindReplicasInsufficientNodes(t *testing.T) {
	ns := NewNetworkVideoContentService([]string{"node-a", "node-b"})

	if _, err := ns.FindReplicas("video1/segment001.ts"); err == nil {
		t.Fatal("expected insufficient storage nodes error")
	}
}

func TestFindReplicasWraparound(t *testing.T) {
	ring := []virtualNode{
		{hash: 0, addr: "node-a"},
		{hash: 1, addr: "node-a"},
		{hash: 2, addr: "node-b"},
		{hash: 3, addr: "node-c"},
	}

	replicas, err := findReplicaAddrs("video1/segment001.ts", ring)
	if err != nil {
		t.Fatal(err)
	}

	if replicas[0] != "node-a" || replicas[1] != "node-b" || replicas[2] != "node-c" {
		t.Fatalf("unexpected replica placement: %v", replicas)
	}
}
