package web

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	clientv3 "go.etcd.io/etcd/client/v3"
)

func normalizeMembership(addresses []string) ([]string, error) {
	seen := make(map[string]struct{}, len(addresses))
	result := make([]string, 0, len(addresses))

	for _, addr := range addresses {
		if addr == "" {
			return nil, fmt.Errorf("storage address must not be empty")
		}

		if _, exists := seen[addr]; exists {
			return nil, fmt.Errorf("duplicate storage address: %s", addr)
		}

		seen[addr] = struct{}{}
		result = append(result, addr)
	}

	sort.Strings(result)

	return result, nil
}

func (es *EtcdVideoMetadataService) LoadOrInitMembership(ctx context.Context, configured []string) ([]string, error) {
	addresses, err := normalizeMembership(configured)
	if err != nil {
		return nil, err
	}

	data, err := json.Marshal(addresses)
	if err != nil {
		return nil, err
	}

	response, err := es.etcdClient.Txn(ctx).
		If(clientv3.Compare(clientv3.Version(clusterMembershipKey), "=", 0)).
		Then(clientv3.OpPut(clusterMembershipKey, string(data))).
		Else(clientv3.OpGet(clusterMembershipKey)).
		Commit()

	if err != nil {
		return nil, fmt.Errorf("load or initialize membership: %w", err)
	}

	if response.Succeeded {
		return addresses, nil
	}

	result := response.Responses[0].GetResponseRange()

	if result == nil || len(result.Kvs) != 1 {
		return nil, fmt.Errorf("invalid membership response")
	}

	var persisted []string

	if err := json.Unmarshal(result.Kvs[0].Value, &persisted); err != nil {
		return nil, fmt.Errorf("decode membership: %w", err)
	}

	if persisted == nil {
		return nil, fmt.Errorf("persisted membership must be a JSON array")
	}

	return normalizeMembership(persisted)
}
