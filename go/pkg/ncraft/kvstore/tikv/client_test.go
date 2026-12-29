package tikv

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tikv/client-go/v2/rawkv"
	"github.com/tikv/client-go/v2/testutils"
	driver "github.com/tikv/client-go/v2/tikv"
)

// Exercise the real v2 RawKV API against an in-process TiKV store. No PD
// address, live credentials or network service is needed for this test.
func TestRawKVBucketIsolation(t *testing.T) {
	rpc, cluster, pd, err := testutils.NewMockTiKV("", nil)
	require.NoError(t, err)
	testutils.BootstrapWithSingleStore(cluster)
	client := rawkv.ClientProbe{Client: &rawkv.Client{}}
	client.SetPDClient(pd)
	client.SetRegionCache(driver.NewRegionCache(pd))
	client.SetRPCClient(rpc)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	ctx := t.Context()
	first := &Store{cli: client.Client, bucketName: "first"}
	second := &Store{cli: client.Client, bucketName: "second"}
	keys := [][]byte{[]byte("a"), []byte("b")}
	values := [][]byte{[]byte("one"), []byte("two")}
	require.NoError(t, second.Put(ctx, keys[0], []byte("separate")))
	require.NoError(t, first.BatchPut(ctx, keys, values))
	got, err := first.BatchGet(ctx, keys)
	require.NoError(t, err)
	require.Equal(t, values, got)
	names, got, err := first.Scan(ctx, nil, nil, 10)
	require.NoError(t, err)
	require.Equal(t, keys, names)
	require.Equal(t, values, got)
	require.NoError(t, first.DeleteRange(ctx, nil, nil))
	names, _, err = first.Scan(ctx, nil, nil, 10)
	require.NoError(t, err)
	require.Empty(t, names)
	saved, err := second.Get(ctx, keys[0])
	require.NoError(t, err)
	require.Equal(t, []byte("separate"), saved)
	require.NoError(t, second.BatchDelete(ctx, keys))
	saved, err = second.Get(ctx, keys[0])
	require.NoError(t, err)
	require.Nil(t, saved)
}
