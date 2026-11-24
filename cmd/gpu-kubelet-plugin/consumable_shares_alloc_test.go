/*
Copyright The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/dynamic-resource-allocation/cel"
	"k8s.io/dynamic-resource-allocation/structured"

	"sigs.k8s.io/dra-driver-nvidia-gpu/pkg/featuregates"
)

const (
	allocTestDriver = "gpu.nvidia.com"
	allocTestPool   = "node-a"
	allocTestNode   = "node-a"
	allocTestClass  = "mig.nvidia.com"
)

type allocTestClassLister []*resourceapi.DeviceClass

func (l allocTestClassLister) List() ([]*resourceapi.DeviceClass, error) { return l, nil }

func (l allocTestClassLister) Get(name string) (*resourceapi.DeviceClass, error) {
	for _, c := range l {
		if c.Name == name {
			return c, nil
		}
	}
	return nil, fmt.Errorf("device class %q not found", name)
}

func quantities(m map[string]string) map[resourceapi.QualifiedName]resource.Quantity {
	out := make(map[resourceapi.QualifiedName]resource.Quantity, len(m))
	for k, v := range m {
		out[resourceapi.QualifiedName(k)] = resource.MustParse(v)
	}
	return out
}

// gb200MIG7gCaps mirrors the capacities a GB200 7g.186gb MIG device advertises.
var gb200MIG7gCaps = map[string]string{
	"copyEngines":     "16",
	"decoders":        "7",
	"encoders":        "0",
	"jpegEngines":     "7",
	"memory":          "188928Mi",
	"multiprocessors": "152",
	"ofaEngines":      "2",
}

// staticMIGCaps mirrors a static MIG device, which also advertises memorySliceN.
var staticMIGCaps = map[string]string{
	"copyEngines":     "4",
	"decoders":        "2",
	"encoders":        "0",
	"jpegEngines":     "0",
	"memory":          "40192Mi",
	"multiprocessors": "42",
	"ofaEngines":      "0",
	"memorySlice0":    "1",
	"memorySlice1":    "1",
}

type allocTestClaim struct {
	requests      map[string]string
	wantAllocated bool
}

// TestConsumableSharesAllocator runs the real structured (scheduler) allocator
// against a device published through applyConsumableShares and allocates
// claims one after another, carrying earlier allocations forward as
// allocated state the way kube-scheduler does.
func TestConsumableSharesAllocator(t *testing.T) {
	tests := []struct {
		name   string
		flag   string
		caps   map[string]string
		claims []allocTestClaim
	}{
		{
			name: "unlimited: two memory-only claims share one MIG device",
			flag: "unlimited",
			caps: gb200MIG7gCaps,
			claims: []allocTestClaim{
				{requests: map[string]string{"memory": "4Gi"}, wantAllocated: true},
				{requests: map[string]string{"memory": "4Gi"}, wantAllocated: true},
			},
		},
		{
			name: "unlimited: two memory-only claims share one static MIG device with memory slices",
			flag: "unlimited",
			caps: staticMIGCaps,
			claims: []allocTestClaim{
				{requests: map[string]string{"memory": "4Gi"}, wantAllocated: true},
				{requests: map[string]string{"memory": "4Gi"}, wantAllocated: true},
			},
		},
		{
			name: "memory: two memory-only claims share one MIG device",
			flag: "memory",
			caps: gb200MIG7gCaps,
			claims: []allocTestClaim{
				{requests: map[string]string{"memory": "4Gi"}, wantAllocated: true},
				{requests: map[string]string{"memory": "4Gi"}, wantAllocated: true},
			},
		},
		{
			name: "shares 2: two single-share claims share one MIG device",
			flag: "2",
			caps: gb200MIG7gCaps,
			claims: []allocTestClaim{
				{requests: map[string]string{"shares": "1"}, wantAllocated: true},
				{requests: map[string]string{"shares": "1"}, wantAllocated: true},
			},
		},
		{
			name: "shares 4: two single-share claims share one MIG device",
			flag: "4",
			caps: gb200MIG7gCaps,
			claims: []allocTestClaim{
				{requests: map[string]string{"shares": "1"}, wantAllocated: true},
				{requests: map[string]string{"shares": "1"}, wantAllocated: true},
			},
		},
		{
			name: "unlimited: claim requesting multiprocessors is not allocatable",
			flag: "unlimited",
			caps: gb200MIG7gCaps,
			claims: []allocTestClaim{
				{requests: map[string]string{"multiprocessors": "10"}, wantAllocated: false},
			},
		},
		{
			name: "shares 2: claim requesting multiprocessors is not allocatable",
			flag: "2",
			caps: gb200MIG7gCaps,
			claims: []allocTestClaim{
				{requests: map[string]string{"multiprocessors": "10"}, wantAllocated: false},
			},
		},
	}

	gates := featuregates.FeatureGates()
	prev := gates.Enabled(featuregates.ConsumableShares)
	t.Cleanup(func() {
		_ = gates.SetFromMap(map[string]bool{string(featuregates.ConsumableShares): prev})
	})
	require.NoError(t, gates.SetFromMap(map[string]bool{string(featuregates.ConsumableShares): true}))

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			dev := resourceapi.Device{Name: "gpu-0-mig-0", Capacity: map[resourceapi.QualifiedName]resourceapi.DeviceCapacity{}}
			for k, q := range quantities(tc.caps) {
				dev.Capacity[k] = resourceapi.DeviceCapacity{Value: q}
			}
			applyConsumableShares(&dev, &Config{flags: &Flags{consumableShares: tc.flag}})

			slices := []*resourceapi.ResourceSlice{{
				ObjectMeta: metav1.ObjectMeta{Name: "slice-0"},
				Spec: resourceapi.ResourceSliceSpec{
					Driver:   allocTestDriver,
					Pool:     resourceapi.ResourcePool{Name: allocTestPool, ResourceSliceCount: 1},
					NodeName: new(allocTestNode),
					Devices:  []resourceapi.Device{dev},
				},
			}}
			classes := allocTestClassLister{{ObjectMeta: metav1.ObjectMeta{Name: allocTestClass}}}
			node := &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: allocTestNode}}
			features := structured.Features{ConsumableCapacity: true}

			state := structured.AllocatedState{
				AllocatedDevices:         sets.New[structured.DeviceID](),
				AllocatedSharedDeviceIDs: sets.New[structured.SharedDeviceID](),
				AggregatedCapacity:       structured.NewConsumedCapacityCollection(),
			}

			for i, c := range tc.claims {
				claim := &resourceapi.ResourceClaim{
					ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("claim-%d", i), Namespace: "default", UID: types.UID(fmt.Sprintf("uid-%d", i))},
					Spec: resourceapi.ResourceClaimSpec{Devices: resourceapi.DeviceClaim{
						Requests: []resourceapi.DeviceRequest{{
							Name: "mig",
							Exactly: &resourceapi.ExactDeviceRequest{
								DeviceClassName: allocTestClass,
								AllocationMode:  resourceapi.DeviceAllocationModeExactCount,
								Count:           1,
								Capacity:        &resourceapi.CapacityRequirements{Requests: quantities(c.requests)},
							},
						}},
					}},
				}

				allocator, err := structured.NewAllocator(ctx, features, state, classes, slices, cel.NewCache(10, cel.Features{}))
				require.NoError(t, err)
				results, err := allocator.Allocate(ctx, node, []*resourceapi.ResourceClaim{claim})
				require.NoError(t, err, "claim %d %v", i, c.requests)

				if !c.wantAllocated {
					require.Empty(t, results, "claim %d requesting %v must not be allocatable; device capacities: %v", i, c.requests, dev.Capacity)
					continue
				}
				require.Len(t, results, 1, "claim %d requesting %v must be allocatable (after %d earlier claim(s)); device capacities: %v", i, c.requests, i, dev.Capacity)

				// Carry the allocation forward exactly like the scheduler's
				// claim tracker does for shared (multi-allocatable) devices.
				for _, r := range results[0].Devices.Results {
					id := structured.MakeDeviceID(r.Driver, r.Pool, r.Device)
					if r.ShareID == nil {
						state.AllocatedDevices.Insert(id)
						continue
					}
					state.AllocatedSharedDeviceIDs.Insert(structured.MakeSharedDeviceID(id, r.ShareID))
					if r.ConsumedCapacity != nil {
						state.AggregatedCapacity.Insert(structured.NewDeviceConsumedCapacity(id, r.ConsumedCapacity))
					}
				}
			}
		})
	}
}
