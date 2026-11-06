package nodescope

import (
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSiteAndStreamFiltering(t *testing.T) {
	namespace := &model.Namespace{SyncNodeIds: []uint64{7}}
	sites := []*model.Site{
		{Path: "/etc/nginx/sites-available/a", SyncNodeIDs: []uint64{7}},
		{Path: "/etc/nginx/sites-available/b", Namespace: namespace},
		{Path: "/etc/nginx/sites-available/c", SyncNodeIDs: []uint64{8}},
	}
	filtered := FilterSites(sites, 7)
	require.Len(t, filtered, 2)

	streams := []*model.Stream{
		{Path: "/etc/nginx/streams-available/a", SyncNodeIDs: []uint64{7}},
		{Path: "/etc/nginx/streams-available/b", Namespace: namespace},
		{Path: "/etc/nginx/streams-available/c", SyncNodeIDs: []uint64{8}},
	}
	require.Len(t, FilterStreams(streams, 7), 2)
	require.False(t, StreamTargetedAt(nil, 7))
}

func TestRuntimeNodeID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	context2, _ := gin.CreateTestContext(httptest.NewRecorder())
	nodecontext.Set(context2, &model.Node{Model: model.Model{ID: 4}, Kind: model.NodeKindRuntime})
	id, ok := RuntimeNodeID(context2)
	require.True(t, ok)
	require.EqualValues(t, 4, id)

	full, _ := gin.CreateTestContext(httptest.NewRecorder())
	nodecontext.Set(full, &model.Node{Kind: model.NodeKindFull})
	_, ok = RuntimeNodeID(full)
	require.False(t, ok)
}
