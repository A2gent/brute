package speechengine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type hubCacheFixture struct {
	t     *testing.T
	cache string
}

func newHubCacheFixture(t *testing.T) hubCacheFixture {
	t.Helper()
	cache := t.TempDir()
	t.Setenv("HF_HUB_CACHE", cache)
	fixture := hubCacheFixture{t: t, cache: cache}
	fixture.write(filepath.Join("blobs", sharedBlobsMarker), 2)
	return fixture
}

func (f hubCacheFixture) write(rel string, size int) {
	f.t.Helper()
	path := filepath.Join(f.cache, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f hubCacheFixture) sharedBlob(prefix string, size int) string {
	f.t.Helper()
	hash := prefix + strings.Repeat("0", 64-len(prefix))
	f.write(filepath.Join("blobs", hash[:2], hash), size)
	f.write(filepath.Join("blobs", hash[:2], hash+".refs"), 10)
	f.write(filepath.Join("blobs", hash[:2], hash+".lock"), 0)
	return hash
}

func (f hubCacheFixture) link(repo, etag, hash string) {
	f.t.Helper()
	blobs := filepath.Join(f.cache, repo, "blobs")
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "blobs", hash[:2], hash), filepath.Join(blobs, etag)); err != nil {
		f.t.Fatal(err)
	}
	snapshot := filepath.Join(f.cache, repo, "snapshots", "rev")
	if err := os.MkdirAll(snapshot, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "blobs", etag), filepath.Join(snapshot, etag+".bin")); err != nil {
		f.t.Fatal(err)
	}
}

func (f hubCacheFixture) exists(rel string) bool {
	_, err := os.Lstat(filepath.Join(f.cache, rel))
	return err == nil
}

func TestCacheSizeFollowsSharedBlobSymlinksOnce(t *testing.T) {
	f := newHubCacheFixture(t)
	weights := f.sharedBlob("ab", 1000)
	f.write("models--org--name/blobs/config", 30)
	f.write("models--org--name/blobs/part.1111.incomplete", 7)
	f.link("models--org--name", "etag1", weights)
	f.link("models--org--name", "etag2", weights)
	f.write("models--other--name/blobs/config", 500)

	if _, size := ModelCacheInfo(EngineKokoro, "org/name"); size != 1000+30+7 {
		t.Fatalf("size = %d, want 1037", size)
	}
}

func TestCacheSizeIgnoresSymlinksOutsideSharedStore(t *testing.T) {
	f := newHubCacheFixture(t)
	f.write("elsewhere/big", 900)
	f.write("blobs/ab/not-a-hash", 800)
	blobs := filepath.Join(f.cache, "models--org--name", "blobs")
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, dest := range map[string]string{
		"outside": filepath.Join("..", "..", "elsewhere", "big"),
		"badname": filepath.Join("..", "..", "blobs", "ab", "not-a-hash"),
	} {
		if err := os.Symlink(dest, filepath.Join(blobs, name)); err != nil {
			t.Fatal(err)
		}
	}
	f.write("models--org--name/blobs/config", 30)

	if got := cacheSize(filepath.Join(f.cache, "models--org--name")); got != 30 {
		t.Fatalf("cacheSize = %d, want 30", got)
	}
}

func TestDeleteModelCacheRemovesOnlyUnreferencedSharedBlobs(t *testing.T) {
	f := newHubCacheFixture(t)
	own := f.sharedBlob("ab", 1000)
	common := f.sharedBlob("cd", 2000)
	foreign := f.sharedBlob("ef", 3000)
	f.link("models--org--name", "etag1", own)
	f.link("models--org--name", "etag2", common)
	f.link("models--other--name", "etag3", common)
	f.link("models--other--name", "etag4", foreign)

	if _, err := DeleteModelCache(EngineKokoro, "org/name"); err != nil {
		t.Fatal(err)
	}
	if f.exists("models--org--name") {
		t.Fatal("model folder should be deleted")
	}
	if f.exists(filepath.Join("blobs", "ab", own)) || f.exists(filepath.Join("blobs", "ab", own+".refs")) {
		t.Fatal("unreferenced shared blob and its manifest should be deleted")
	}
	for _, kept := range []string{
		filepath.Join("blobs", "cd", common),
		filepath.Join("blobs", "cd", common+".refs"),
		filepath.Join("blobs", "ef", foreign),
		filepath.Join("blobs", sharedBlobsMarker),
		"models--other--name",
	} {
		if !f.exists(kept) {
			t.Fatalf("%s should be kept", kept)
		}
	}
	if _, size := ModelCacheInfo(EngineQwen3TTS, "other/name"); size != 5000 {
		t.Fatalf("other model size = %d, want 5000", size)
	}
}

func TestDeleteModelCacheKeepsSharedBlobsWithoutStoreMarker(t *testing.T) {
	f := newHubCacheFixture(t)
	own := f.sharedBlob("ab", 1000)
	f.link("models--org--name", "etag1", own)
	if err := os.Remove(filepath.Join(f.cache, "blobs", sharedBlobsMarker)); err != nil {
		t.Fatal(err)
	}

	if _, err := DeleteModelCache(EngineKokoro, "org/name"); err != nil {
		t.Fatal(err)
	}
	if !f.exists(filepath.Join("blobs", "ab", own)) {
		t.Fatal("blob in an unmarked store must not be deleted")
	}
}

func TestDeleteModelCacheNeverTouchesFilesOutsideSharedStore(t *testing.T) {
	f := newHubCacheFixture(t)
	f.write("elsewhere/big", 900)
	blobs := filepath.Join(f.cache, "models--org--name", "blobs")
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "elsewhere", "big"), filepath.Join(blobs, "outside")); err != nil {
		t.Fatal(err)
	}

	if _, err := DeleteModelCache(EngineKokoro, "org/name"); err != nil {
		t.Fatal(err)
	}
	if !f.exists("elsewhere/big") {
		t.Fatal("file outside the shared store must not be deleted")
	}
}
