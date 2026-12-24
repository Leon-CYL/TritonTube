package web

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

type MembershipStore interface {
	SaveMembership(ctx context.Context, current, proposed []string) error
}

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

	addresses, err = normalizeMembership(persisted)
	if err != nil {
		return nil, err
	}

	kv := result.Kvs[0]

	fence, err := es.etcdClient.Txn(ctx).
		If(clientv3.Compare(clientv3.ModRevision(clusterMembershipKey), "=", kv.ModRevision)).
		Then(clientv3.OpPut(clusterMembershipKey, string(kv.Value))).
		Commit()

	if err != nil {
		return nil, err
	}

	if !fence.Succeeded {
		return nil, fmt.Errorf("membership changed during startup; retry startup")
	}

	return addresses, nil
}

func (es *EtcdVideoMetadataService) SaveMembership(ctx context.Context, current, proposed []string) error {
	currentData, err := json.Marshal(current)
	if err != nil {
		return err
	}

	proposedData, err := json.Marshal(proposed)
	if err != nil {
		return err
	}

	readCtx, cancelRead := context.WithTimeout(ctx, 5*time.Second)
	response, err := es.etcdClient.Get(readCtx, clusterMembershipKey)
	cancelRead()

	if err != nil {
		return err
	}

	if len(response.Kvs) != 1 {
		return fmt.Errorf("persisted membership not found")
	}

	kv := response.Kvs[0]

	if string(kv.Value) != string(currentData) {
		return fmt.Errorf("persisted membership differs from current membership")
	}

	commit := func(commitCtx context.Context) error {
		result, err := es.etcdClient.Txn(commitCtx).
			If(clientv3.Compare(clientv3.ModRevision(clusterMembershipKey), "=", kv.ModRevision)).
			Then(clientv3.OpPut(clusterMembershipKey, string(proposedData))).
			Else(clientv3.OpGet(clusterMembershipKey)).
			Commit()

		if err != nil {
			return err
		}

		if result.Succeeded {
			return nil
		}

		stored := result.Responses[0].GetResponseRange()

		if stored != nil && len(stored.Kvs) == 1 && string(stored.Kvs[0].Value) == string(proposedData) {
			return nil
		}

		return fmt.Errorf("membership transaction conflict")
	}

	commitCtx, cancelCommit := context.WithTimeout(ctx, 5*time.Second)
	err = commit(commitCtx)
	cancelCommit()

	if err == nil {
		return nil
	}

	// Retry the same transaction to resolve a potentially ambiguous commit.
	retryCtx, cancelRetry := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelRetry()

	return commit(retryCtx)
}

func membershipAddresses(servers map[string]struct{}) []string {
	addresses := make([]string, 0, len(servers))
	for addr := range servers {
		addresses = append(addresses, addr)
	}
	sort.Strings(addresses)
	return addresses
}
