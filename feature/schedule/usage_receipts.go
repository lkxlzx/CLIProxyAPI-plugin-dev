package schedule

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// The credential only needs a small, atomic working set. Archive confirmed
// receipts BEFORE dropping them from the next document write. This also covers
// receipts whose earlier save reply was lost and whose journal is still live.
// Use execution identity rather than RequestedAt for retention: an event may
// first arrive years after its accounting window. All calls hold AuthDocLock.
const maxUsageReceipts = 128

func receiptPath(dir, owner, id string) string {
	// 16 shards per account, no raw credential or request identifiers in paths.
	return filepath.Join(dir, "receipts", usageDigest(owner, usageDigest(id)[:1])+".dat")
}

func readReceipts(path string) (map[string]bool, error) {
	set := map[string]bool{}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return set, nil
	}
	if err != nil || json.Unmarshal(raw, &set) != nil || set == nil {
		return nil, errors.New("usage receipt archive unreadable")
	}
	return set, nil
}

func (q *tokenQuotaConfig) usageRecorded(dir, owner, id string) (bool, error) {
	if q.UsageEvents[id] {
		return true, nil
	}
	set, err := readReceipts(receiptPath(dir, owner, id))
	return set[id], err
}

func (q *tokenQuotaConfig) addReceipt(dir, owner, id string) error {
	if len(q.UsageEvents) >= maxUsageReceipts {
		shards := map[string][]string{}
		for key := range q.UsageEvents {
			path := receiptPath(dir, owner, key)
			shards[path] = append(shards[path], key)
		}
		for path, keys := range shards {
			set, err := readReceipts(path)
			if err != nil {
				return err
			}
			for _, key := range keys {
				set[key] = true
			}
			if err := writeUsageFile(path, set); err != nil {
				return err
			}
		}
		clear(q.UsageEvents)
	}
	if q.UsageEvents == nil {
		q.UsageEvents = map[string]bool{}
	}
	q.UsageEvents[id] = true
	return nil
}
