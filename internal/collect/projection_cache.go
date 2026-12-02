package collect

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"time"

	"lzsync/internal/forks"
	"lzsync/internal/hub"
	"lzsync/internal/realmc"
)

// Bound both the extra disk read and the serialized projections kept by a runner.
const projectionBudget = 64 << 20

type realmStamp struct {
	file os.FileInfo
	hash [sha256.Size]byte
}

func fingerprintRealm(path string) realmStamp {
	f, err := os.Open(path)
	if err != nil {
		return realmStamp{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > projectionBudget {
		return realmStamp{}
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, info.Size()+1))
	if err != nil || n != info.Size() {
		return realmStamp{}
	}
	stamp := realmStamp{file: info}
	h.Sum(stamp.hash[:0])
	return stamp
}

func (s realmStamp) matchesFile(path string) bool {
	if s.file == nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && os.SameFile(info, s.file) && info.Size() == s.file.Size() &&
		info.ModTime().Equal(s.file.ModTime())
}

type projectionEntry struct {
	hash    [sha256.Size]byte
	version uint64
	data    []byte
}

// Cache only the native-to-Go projection. Every call opens a guarded Realm read
// transaction and runs the normal scope, SQLite, ini and file-store steps.
func (r *Runner) projectRealm(ro *realmc.Realm, target forks.LibraryRef, prog ProgressFunc, stamp realmStamp) (hub.Snapshot, error) {
	version, ok := ro.ReadVersion()
	if !ok || !stamp.matchesFile(target.RealmPath) {
		return project(ro, target, prog)
	}
	r.projectionMu.Lock()
	entry := r.projections[target.ForkID]
	r.projectionMu.Unlock()
	if entry.data != nil && entry.version == version && entry.hash == stamp.hash {
		var snap hub.Snapshot
		if json.Unmarshal(entry.data, &snap) == nil {
			snap.CollectedAt = time.Now().UTC()
			if prog != nil {
				prog(StageProject, 1, 1)
			}
			return snap, nil
		}
	}
	snap, err := project(ro, target, prog)
	if err != nil || !stamp.matchesFile(target.RealmPath) {
		return snap, err
	}
	// Bracket a new projection with full-file hashes. A restore may reuse both
	// transaction numbers and timestamps, including on the same inode.
	after := fingerprintRealm(target.RealmPath)
	if after.file == nil || after.hash != stamp.hash || !stamp.matchesFile(target.RealmPath) {
		return snap, nil
	}
	data, err := json.Marshal(snap)
	if err == nil && len(data) <= projectionBudget {
		r.projectionMu.Lock()
		if r.projections == nil {
			r.projections = make(map[string]projectionEntry)
		}
		delete(r.projections, target.ForkID)
		size := len(data)
		for _, other := range r.projections {
			size += len(other.data)
		}
		if size > projectionBudget {
			clear(r.projections)
		}
		r.projections[target.ForkID] = projectionEntry{stamp.hash, version, data}
		r.projectionMu.Unlock()
	}
	return snap, nil
}
