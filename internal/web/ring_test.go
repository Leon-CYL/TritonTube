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
