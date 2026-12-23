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
