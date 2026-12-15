package inventorydb

import (
	"encoding/json"
	"errors"

	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
)

// Only the SQLite payload uses this extension. Snapshot.Evidence has json:"-"
// so every existing public projection keeps exactly its original v1 fields.
// Pre-O1 storage readers ignore the additive field in json.Unmarshal.
type storedFolderSnapshot struct {
	folderinventory.Snapshot
	Evidence *folderinventory.Evidence `json:"folder_evidence,omitempty"`
}

func marshalFolderSnapshot(owner string, snapshot folderinventory.Snapshot) ([]byte, error) {
	if err := snapshot.Evidence.Validate(owner, snapshot); err != nil {
		return nil, err
	}
	return json.Marshal(storedFolderSnapshot{Snapshot: snapshot, Evidence: snapshot.Evidence.Canonical()})
}

func unmarshalFolderSnapshot(payload []byte, owner, key string) (folderinventory.Snapshot, error) {
	var stored storedFolderSnapshot
	if err := json.Unmarshal(payload, &stored); err != nil {
		return folderinventory.Snapshot{}, err
	}
	stored.Snapshot.Evidence = stored.Evidence
	if stored.Evidence != nil {
		if stored.ObservedAt.UTC().Format(folderTimeLayout) != key {
			return folderinventory.Snapshot{}, errors.New("folder evidence observation differs from stored key")
		}
		if err := stored.Evidence.Validate(owner, stored.Snapshot); err != nil {
			return folderinventory.Snapshot{}, err
		}
	}
	return stored.Snapshot, nil
}
