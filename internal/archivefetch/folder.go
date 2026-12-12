package archivefetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/tgsh-app/tgsh-open"
	"github.com/tgsh-app/tgsh-open/internal/archivedb"
	"github.com/tgsh-app/tgsh-open/internal/folderinventory"
	"github.com/tgsh-app/tgsh-open/internal/gotdconfig"
	"github.com/tgsh-app/tgsh-open/internal/inventorydb"
)

type FolderOptions struct {
	Options
	InventoryDB, Profile string
	FolderID             int
	Plan                 bool
}

type FolderUpdateResult struct {
	Account       string                             `json:"account"`
	Profile       string                             `json:"profile"`
	OwnerUserID   string                             `json:"owner_user_id"`
	OwnerVerified bool                               `json:"owner_verified"`
	Snapshot      archivedb.FolderObservation        `json:"snapshot"`
	Folder        folderinventory.Folder             `json:"folder"`
	Window        archivedb.Window                   `json:"window"`
	Change        *archivedb.FolderCompositionChange `json:"composition_change,omitempty"`
	Results       []FolderSourceResult               `json:"results"`
	Mode          string                             `json:"mode"`
	Summary       FolderUpdateSummary                `json:"summary"`
}

// Complete preserves the live command's legacy exit rule for supported sources.
func (r FolderUpdateResult) Complete() bool {
	if !r.snapshotComplete() {
		return false
	}
	for _, source := range r.Results {
		if source.Update != nil && len(source.Update.Remaining) > 0 {
			return false
		}
	}
	return true
}

func (r FolderUpdateResult) snapshotComplete() bool {
	return r.Snapshot.Complete && r.Folder.Status == inventory.Complete
}

type FolderSourceResult struct {
	inventory.Key
	Availability string               `json:"availability"`
	Status       string               `json:"status"`
	Reason       string               `json:"reason,omitempty"`
	Error        string               `json:"error,omitempty"`
	Update       *UpdateResult        `json:"update,omitempty"`
	Coverage     FolderSourceCoverage `json:"coverage"`
}

func UpdateFolder(ctx context.Context, opts FolderOptions, diagnostics io.Writer) (*FolderUpdateResult, error) {
	return updateFolder(ctx, opts, func(opts Options, diagnostics io.Writer) runSession {
		return archiveSession(opts, stopOnFloodWait(diagnostics))
	}, diagnostics)
}

func updateFolder(ctx context.Context, opts FolderOptions,
	session func(Options, io.Writer) runSession, diagnostics io.Writer) (_ *FolderUpdateResult, err error) {
	if strings.TrimSpace(opts.DB) == "" || strings.TrimSpace(opts.InventoryDB) == "" ||
		strings.TrimSpace(opts.Profile) == "" || strings.TrimSpace(opts.Account) == "" || opts.FolderID <= 0 {
		return nil, errors.New("archive update-folder requires --db, --inventory-db, --profile, --folder and --account")
	}
	if _, err := parseDates(opts.From, opts.To, opts.Timezone); err != nil {
		return nil, err
	}
	if err := gotdconfig.ValidateExpectedOwner(opts.ExpectedOwner); err != nil {
		return nil, err
	}
	if err := distinctFolderDatabases(opts.InventoryDB, opts.DB); err != nil {
		return nil, err
	}
	view, err := inventorydb.ShowFolders(ctx, opts.InventoryDB, opts.Profile)
	if err != nil {
		return nil, fmt.Errorf("read saved folders: %w", err)
	}
	if !inventory.ValidID(view.OwnerUserID) || view.ObservedAt.IsZero() {
		return nil, errors.New("saved folder snapshot requires an owner and observation time")
	}
	folder, err := findSavedFolder(view.Folders, opts.FolderID)
	if err != nil {
		return nil, err
	}
	result := &FolderUpdateResult{
		Account: opts.Account, Profile: view.Profile, OwnerUserID: view.OwnerUserID,
		Snapshot: archivedb.FolderObservation{ObservedAt: view.ObservedAt, Complete: view.Complete},
		Folder:   folder,
		Window:   archivedb.Window{From: opts.From, To: opts.To, Timezone: opts.Timezone},
		Results:  make([]FolderSourceResult, len(folder.Members)),
		Mode:     "update",
		Summary:  FolderUpdateSummary{AsOf: opts.now().UTC()},
	}
	if opts.Plan {
		result.Mode = "plan"
	}
	defer func() { result.summarize(err) }()
	members := make([]inventory.Key, 0, len(folder.Members))
	for i, member := range folder.Members {
		members = append(members, member.Key)
		result.Results[i] = classifyFolderSource(member)
	}
	if opts.ExpectedOwner != "" && opts.ExpectedOwner != view.OwnerUserID {
		return result, fmt.Errorf("profile %q is bound to owner %s, which differs from --expect-owner %s",
			view.Profile, view.OwnerUserID, opts.ExpectedOwner)
	}
	ownerID, err := strconv.ParseInt(view.OwnerUserID, 10, 64)
	if err != nil {
		return result, err
	}
	scope := archivedb.FolderScope{
		CoverageScope: archivedb.CoverageScope{Account: opts.Account, OwnerID: ownerID},
		Profile:       view.Profile, FolderID: folder.ID,
	}
	if opts.Plan {
		_, err := result.readCoverage(ctx, opts, scope.CoverageScope)
		return result, err
	}
	opts.ExpectedOwner = view.OwnerUserID
	var callbackErr error
	runErr := session(opts.Options, diagnostics)(ctx, func(sessionCtx context.Context, api *tg.Client, ownerID int64) (err error) {
		defer func() { callbackErr = err }()
		if ownerID != scope.OwnerID {
			return fmt.Errorf("verified Telegram owner differs from saved profile owner: %w", gotdconfig.ErrOwnerMismatch)
		}
		result.OwnerVerified = true
		observation := archivedb.FolderObservation{ObservedAt: view.ObservedAt, Complete: result.snapshotComplete()}
		change, err := archivedb.RecordFolderComposition(sessionCtx, opts.DB, scope, observation, members)
		if err != nil {
			return fmt.Errorf("record folder composition: %w", err)
		}
		result.Change = &change
		days, err := result.readCoverage(sessionCtx, opts, scope.CoverageScope)
		if err != nil {
			return err
		}
		var failures []error
		for i, member := range folder.Members {
			if err := sessionCtx.Err(); err != nil {
				return errors.Join(append(failures, err)...)
			}
			source := &result.Results[i]
			if source.Status == "unsupported" {
				continue
			}
			target := folderPeer(member.Key)
			err := updateFolderSource(sessionCtx, ctx, api, opts.Options, ownerID, member, source, target,
				days[target.archiveID()], result.Summary.AsOf, diagnostics)
			if err == nil {
				continue
			}
			failures = append(failures, fmt.Errorf("%s %s: %w", member.PeerType, member.PeerID, err))
			switch folderFailure(errors.Join(err, sessionCtx.Err())) {
			case "interrupted":
				source.Reason = "interrupted"
				return errors.Join(append(failures, sessionCtx.Err())...)
			case "flood_wait":
				source.Reason = "flood_wait"
				return errors.Join(failures...)
			}
		}
		return errors.Join(append(failures, sessionCtx.Err())...)
	})
	if callbackErr != nil && !errors.Is(runErr, callbackErr) {
		runErr = errors.Join(callbackErr, runErr)
	}
	if runErr != nil {
		return result, runErr
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if result.Change == nil {
		return result, errors.New("Telegram connection ended before the folder update started")
	}
	return result, nil
}

func distinctFolderDatabases(inventoryPath, archivePath string) error {
	inventoryFile, err := os.Stat(inventoryPath)
	if err != nil {
		return fmt.Errorf("stat inventory database: %w", err)
	}
	archiveFile, err := os.Stat(archivePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat archive database: %w", err)
	}
	if os.SameFile(inventoryFile, archiveFile) {
		return errors.New("--db and --inventory-db must be separate files")
	}
	return nil
}

func findSavedFolder(folders []folderinventory.Folder, id int) (folderinventory.Folder, error) {
	var found *folderinventory.Folder
	for i := range folders {
		if folders[i].ID != id {
			continue
		}
		if found != nil {
			return folderinventory.Folder{}, fmt.Errorf("folder ID %d is ambiguous in the saved snapshot", id)
		}
		found = &folders[i]
	}
	if found == nil {
		return folderinventory.Folder{}, fmt.Errorf("folder ID %d is absent from the saved snapshot", id)
	}
	if found.Members == nil {
		found.Members = []folderinventory.Member{}
	}
	return *found, nil
}

func classifyFolderSource(member folderinventory.Member) FolderSourceResult {
	source := FolderSourceResult{Key: member.Key, Availability: "unverified", Status: "skipped", Reason: "not_attempted",
		Coverage: FolderSourceCoverage{Status: "unknown", Days: []FolderCoverageDay{}}}
	if !(member.PeerType == "chat" && member.Kind == "group" ||
		member.PeerType == "channel" && (member.Kind == "broadcast" || member.Kind == "supergroup")) {
		source.Status, source.Reason = "unsupported", "unsupported_source_type"
		source.Coverage.Status = "unsupported"
	}
	return source
}

func folderPeer(key inventory.Key) dialogPeer {
	if !inventory.ValidID(key.PeerID) {
		return dialogPeer{}
	}
	id, _ := strconv.ParseInt(key.PeerID, 10, 64)
	return dialogPeer{key.PeerType, id}
}

func updateFolderSource(ctx, commandCtx context.Context, api *tg.Client, opts Options, ownerID int64,
	member folderinventory.Member, source *FolderSourceResult, target dialogPeer, coverage archivedb.FolderPeerCoverage, asOf time.Time,
	diagnostics io.Writer) (err error) {
	defer func() {
		if err != nil {
			source.Status, source.Error = "error", err.Error()
			switch {
			case errors.Is(err, ErrAccessDenied):
				source.Availability, source.Reason = "unavailable", "access_denied"
			case errors.Is(err, archivedb.ErrBasicChatOwnerConflict):
				source.Reason = "basic_chat_owner_conflict"
			case errors.Is(err, errIncompleteScan):
				source.Reason = "dialog_lookup_incomplete"
			case errors.Is(err, errHistoryPeerMismatch):
				source.Reason = "identity_mismatch"
			}
		}
	}()
	if target.id == 0 {
		source.Reason = "invalid_saved_identity"
		return errors.New("saved peer ID must be a positive decimal ID")
	}
	if coverage.BasicChatConflict {
		return archivedb.ErrBasicChatOwnerConflict
	}
	var peer tg.InputPeerClass
	name := target.String()
	source.Reason = "resolution_failed"
	if member.Kind == "broadcast" && member.Username != nil && usernamePattern.MatchString(*member.Username) {
		name = *member.Username
		channel, err := resolveChannel(ctx, api, name)
		if err != nil {
			return err
		}
		if channel.ChannelID != target.id {
			source.Reason = "identity_mismatch"
			return fmt.Errorf("saved username resolves to channel %d, expected channel %s", channel.ChannelID, member.PeerID)
		}
		peer = channel
		source.Availability = "verified_public"
	} else {
		peer, err = resolveDialog(ctx, api, target, ownerID)
		if err != nil {
			return err
		}
		source.Availability = "verified_dialog"
	}
	source.Reason = "update_failed"
	if _, err := fmt.Fprintf(diagnostics, "archive update-folder %s %s\n", member.PeerType, member.PeerID); err != nil {
		return err
	}
	plan := planUpdate(opts.coverage(target.archiveID(), ownerID), coverage.Days, asOf)
	source.Update, err = executeUpdate(ctx, commandCtx, api, peer, opts.DB, plan, name, opts.now, diagnostics)
	source.Coverage.apply(source.Update)
	if err != nil {
		return err
	}
	if len(source.Update.Remaining) > 0 {
		source.Status, source.Reason = "incomplete", "open_days"
		if len(source.Update.UnavailableFiles) > 0 {
			source.Reason = "unavailable_attachments"
		}
		return nil
	}
	source.Status, source.Reason = "up_to_date", ""
	if len(source.Update.Completed) > 0 {
		source.Status = "updated"
	}
	return nil
}
