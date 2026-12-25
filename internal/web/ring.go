package web

import (
	"fmt"
	"sort"
)

const virtualNodesPerNode = 32
const replicationFactor = 3

type virtualNode struct {
	hash uint64
	addr string
}

func generateVirtualNodes(addr string) []virtualNode {
	nodes := make([]virtualNode, 0, virtualNodesPerNode)

	for i := 0; i < virtualNodesPerNode; i++ {
		key := fmt.Sprintf("%s#%d", addr, i)

		nodes = append(nodes, virtualNode{
			hash: HashStringToUint64(key),
			addr: addr,
		})
	}

	return nodes
}

func buildHashRing(storageServers map[string]struct{}) []virtualNode {
	ring := make([]virtualNode, 0, len(storageServers)*virtualNodesPerNode)

	for addr := range storageServers {
		ring = append(ring, generateVirtualNodes(addr)...)
	}

	sort.Slice(ring, func(i, j int) bool {
		if ring[i].hash == ring[j].hash {
			return ring[i].addr < ring[j].addr
		}
		return ring[i].hash < ring[j].hash
	})

	return ring
}

func findVirtualStorageAddr(key string, ring []virtualNode) string {
	if len(ring) == 0 {
		return ""
	}

	objectID := HashStringToUint64(key)

	index := sort.Search(len(ring), func(i int) bool {
		return ring[i].hash >= objectID
	})

	if index == len(ring) {
		index = 0
	}

	return ring[index].addr
}

func findReplicaAddrs(key string, ring []virtualNode) ([]string, error) {
	if len(ring) == 0 {
		return nil, fmt.Errorf("no storage nodes available")
	}

	objectID := HashStringToUint64(key)
	index := sort.Search(len(ring), func(i int) bool {
		return ring[i].hash >= objectID
	})

	if index == len(ring) {
		index = 0
	}

	replicas := make([]string, 0, replicationFactor)
	seen := make(map[string]struct{}, replicationFactor)

	for i := 0; i < len(ring) && len(replicas) < replicationFactor; i++ {
		addr := ring[(index+i)%len(ring)].addr

		if _, exists := seen[addr]; exists {
			continue
		}

		seen[addr] = struct{}{}
		replicas = append(replicas, addr)
	}

	if len(replicas) != replicationFactor {
		return nil, fmt.Errorf("insufficient storage nodes: need %d, found %d", replicationFactor, len(replicas))
	}

	return replicas, nil
}

func containsAddr(addresses []string, target string) bool {
	for _, addr := range addresses {
		if addr == target {
			return true
		}
	}
	return false
}

func replicaDifference(a, b []string) []string {
	result := make([]string, 0, len(a))

	for _, addr := range a {
		if !containsAddr(b, addr) {
			result = append(result, addr)
		}
	}

	return result
}
