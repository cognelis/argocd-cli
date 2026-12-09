package commands

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	clusterapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/cluster"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/grpc-ecosystem/grpc-gateway/runtime"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

type productClusters struct {
	clusterapi.UnimplementedClusterServiceServer
	t                                     *testing.T
	rotated, updated, registered, removed atomic.Int32
	server, token                         string
}

func productRegisterClusters(t *testing.T, rpc *grpc.Server, gateway *runtime.ServeMux) *productClusters {
	s := &productClusters{t: t}
	clusterapi.RegisterClusterServiceServer(rpc, s)
	require.NoError(t, clusterapi.RegisterClusterServiceHandlerServer(t.Context(), gateway, s))
	return s
}

const fakeClusterURL = "https://cluster.example.invalid"

func productCluster() *appv1.Cluster {
	return &appv1.Cluster{Name: "work", Server: fakeClusterURL, Namespaces: []string{"ns"}, Project: "ops"}
}
func (s *productClusters) List(context.Context, *clusterapi.ClusterQuery) (*appv1.ClusterList, error) {
	return &appv1.ClusterList{Items: []appv1.Cluster{*productCluster()}}, nil
}
func (s *productClusters) Get(_ context.Context, q *clusterapi.ClusterQuery) (*appv1.Cluster, error) {
	require.NotNil(s.t, q.Id)
	if q.Id.Value == "target" {
		return &appv1.Cluster{Name: "target", Server: s.server}, nil
	}
	if q.Id.Type == "name" {
		require.Equal(s.t, "work", q.Id.Value)
	} else {
		require.Equal(s.t, "server", q.Id.Type)
		require.Equal(s.t, fakeClusterURL, productRepoAddress(q.Id.Value))
	}
	return productCluster(), nil
}
func (s *productClusters) Update(_ context.Context, q *clusterapi.ClusterUpdateRequest) (*appv1.Cluster, error) {
	require.Equal(s.t, "name", q.Id.Type)
	require.Equal(s.t, "work", q.Id.Value)
	require.ElementsMatch(s.t, []string{"name", "namespaces", "annotations", "labels"}, q.UpdatedFields)
	require.Equal(s.t, "renamed", q.Cluster.Name)
	require.Equal(s.t, []string{""}, q.Cluster.Namespaces)
	require.Equal(s.t, "east", q.Cluster.Labels["region"])
	require.Equal(s.t, "a=b", q.Cluster.Annotations["description"])
	s.updated.Add(1)
	return q.Cluster, nil
}
func (s *productClusters) RotateAuth(_ context.Context, q *clusterapi.ClusterQuery) (*clusterapi.ClusterResponse, error) {
	require.Equal(s.t, "name", q.Id.Type)
	require.Equal(s.t, "work", q.Id.Value)
	s.rotated.Add(1)
	return &clusterapi.ClusterResponse{}, nil
}
func productTestClusters(t *testing.T, check, fail func(...string) string) {
	t.Helper()
	require.Equal(t, fakeClusterURL+"\n", check("cluster", "list", "-o", "server"))
	var clusters []appv1.Cluster
	require.NoError(t, json.Unmarshal([]byte(check("cluster", "get", "work", fakeClusterURL, "-o", "json")), &clusters))
	require.Len(t, clusters, 2)
	require.Contains(t, check("cluster", "get", "work", "-o", "wide"), "TLS configuration")
	require.Contains(t, check("cluster", "set", "work", "--name", "renamed", "--namespace", "*", "--annotation", "description=a=b", "--label", "region=east"), "updated")
	require.Contains(t, fail("cluster", "set", "work", "--label", "invalid"), "KEY=VALUE")
	require.Contains(t, check("cluster", "rotate-auth", "work"), "rotated auth")
}
