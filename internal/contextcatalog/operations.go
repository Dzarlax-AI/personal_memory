package contextcatalog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const journalDirName = "operations"
const policyDirName = "policies"

type PublishMetadata struct {
	OperationID      string `json:"operation_id,omitempty"`
	Kind             string `json:"kind,omitempty"`
	RunID            string `json:"run_id,omitempty"`
	ProposalChecksum string `json:"proposal_checksum,omitempty"`
	Model            string `json:"model,omitempty"`
	Rules            string `json:"rules,omitempty"`
	Reason           string `json:"reason,omitempty"`
}
type OperationRecord struct {
	OperationID    string          `json:"operation_id"`
	RequestHash    string          `json:"request_hash,omitempty"`
	Kind           string          `json:"kind"`
	Status         string          `json:"status"`
	SourceHash     string          `json:"source_hash,omitempty"`
	TargetHash     string          `json:"target_hash,omitempty"`
	ResultHash     string          `json:"result_hash,omitempty"`
	CreatedAt      string          `json:"created_at"`
	Metadata       PublishMetadata `json:"metadata,omitempty"`
	Changes        []CardChange    `json:"changes,omitempty"`
	PolicyRevision uint64          `json:"policy_revision,omitempty"`
	Reason         string          `json:"reason,omitempty"`
	DesiredHold    bool            `json:"desired_hold,omitempty"`
}
type CardChange struct {
	ProjectID    string `json:"project_id"`
	OldEntryHash string `json:"old_entry_hash,omitempty"`
	NewEntryHash string `json:"new_entry_hash,omitempty"`
}
type ProjectPolicy struct {
	ProjectID        string `json:"project_id"`
	Revision         uint64 `json:"revision"`
	Hold             bool   `json:"hold"`
	HistoricalOnly   bool   `json:"historical_only"`
	CurrentEntryHash string `json:"current_entry_hash"`
	UpdatedAt        string `json:"updated_at"`
	Reason           string `json:"reason,omitempty"`
}
type ReconcileResult struct {
	Reconciled int      `json:"reconciled"`
	Ambiguous  []string `json:"ambiguous,omitempty"`
}

func operationID(kind, parent, target string, m PublishMetadata) string {
	b, _ := json.Marshal([]any{kind, parent, target, m})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func snapshotChanges(dir, parent string, next Snapshot) ([]CardChange, error) {
	var old Snapshot
	if parent != "" {
		var err error
		old, err = LoadSnapshot(dir, parent)
		if err != nil {
			return nil, err
		}
	}
	by := map[string]Entry{}
	for _, e := range old.Entries {
		if e.ProjectID != "" {
			by[e.ProjectID] = e
		}
	}
	out := []CardChange{}
	seen := map[string]bool{}
	for _, e := range next.Entries {
		if e.ProjectID == "" {
			continue
		}
		seen[e.ProjectID] = true
		prior, ok := by[e.ProjectID]
		if !ok || entryHash(prior) != entryHash(e) {
			c := CardChange{ProjectID: e.ProjectID, NewEntryHash: entryHash(e)}
			if ok {
				c.OldEntryHash = entryHash(prior)
			}
			out = append(out, c)
		}
	}
	for id, e := range by {
		if !seen[id] {
			out = append(out, CardChange{ProjectID: id, OldEntryHash: entryHash(e)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProjectID < out[j].ProjectID })
	return out, nil
}
func entryHash(e Entry) string {
	b, _ := json.Marshal(e)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func opPaths(dir, id string) (string, string) {
	d := filepath.Join(dir, journalDirName)
	return filepath.Join(d, id+".intent.json"), filepath.Join(d, id+".receipt.json")
}
func ensurePrivateSubdir(path string) error {
	if err := mkdirPrivate(path); err != nil {
		return err
	}
	return rejectSymlink(path)
}
func writeImmutableJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := writeExclusive(path, b); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}
func readJSON(path string, dst any) error {
	f, err := openRegular(path, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 64*1024))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("operation record must contain exactly one JSON value")
	}
	return nil
}
func writeOperationIntent(dir string, r OperationRecord) error {
	d := filepath.Join(dir, journalDirName)
	if err := ensurePrivateSubdir(d); err != nil {
		return err
	}
	p, _ := opPaths(dir, r.OperationID)
	if !sha256Pattern.MatchString(r.OperationID) {
		return errors.New("operation id is invalid")
	}
	if err := writeImmutableJSON(p, r); err != nil {
		if errors.Is(err, os.ErrExist) {
			var old OperationRecord
			if readJSON(p, &old) == nil && sameIntent(old, r) {
				return nil
			}
		}
		return err
	}
	return nil
}
func writeOperationReceipt(dir string, intent OperationRecord, status, result string) error {
	d := filepath.Join(dir, journalDirName)
	if err := ensurePrivateSubdir(d); err != nil {
		return err
	}
	r := intent
	r.Status = status
	r.ResultHash = result
	if err := validateOperationRecord(r, r.OperationID); err != nil {
		return err
	}
	p := filepath.Join(d, r.OperationID+".receipt.json")
	if err := writeImmutableJSON(p, r); err != nil {
		if errors.Is(err, os.ErrExist) {
			var old OperationRecord
			if readJSON(p, &old) == nil && sameOperation(old, r) {
				return nil
			}
		}
		return err
	}
	return nil
}
func sameOperation(a, b OperationRecord) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// ReconcileOperations resolves intents only when the hash-checked active ancestry
// proves whether the pointer advanced through that operation.
func ReconcileOperations(dir string) (ReconcileResult, error) {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if e := checkExistingAncestors(dir); e != nil {
			return ReconcileResult{}, e
		}
		return ReconcileResult{Ambiguous: []string{}}, nil
	} else if err != nil {
		return ReconcileResult{}, err
	}
	if err := checkDirTree(dir, false); err != nil {
		return ReconcileResult{}, err
	}
	u, e := acquireLock(filepath.Join(dir, lockName))
	if e != nil {
		return ReconcileResult{}, e
	}
	defer u()
	return reconcileLocked(dir)
}
func checkExistingAncestors(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	current := string(os.PathSeparator)
	parts := strings.Split(strings.TrimPrefix(abs, current), string(os.PathSeparator))
	for _, part := range parts {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, e := os.Lstat(current)
		if errors.Is(e, os.ErrNotExist) {
			return nil
		}
		if e != nil {
			return e
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("unsafe catalog path ancestor")
		}
	}
	return nil
}
func reconcileLocked(dir string) (ReconcileResult, error) {
	return reconcileLockedExcept(dir, "")
}
func reconcileLockedExcept(dir, skipID string) (ReconcileResult, error) {
	out := ReconcileResult{Ambiguous: []string{}}
	d := filepath.Join(dir, journalDirName)
	if err := rejectSymlink(d); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return out, err
	}
	files, err := filepath.Glob(filepath.Join(d, "*.intent.json"))
	if err != nil {
		return out, err
	}
	_, active, activeErr := LoadActive(dir)
	if errors.Is(activeErr, ErrNotFound) {
		active = ""
	} else if activeErr != nil {
		return out, activeErr
	}
	chain := map[string]bool{}
	cursor := active
	for cursor != "" && !chain[cursor] {
		chain[cursor] = true
		s, e := LoadSnapshot(dir, cursor)
		if e != nil {
			return out, e
		}
		cursor = s.ParentHash
	}
	for _, p := range files {
		var in OperationRecord
		id := strings.TrimSuffix(filepath.Base(p), ".intent.json")
		if err := readJSON(p, &in); err != nil {
			return out, err
		}
		if err := validateOperationRecord(in, id); err != nil {
			return out, err
		}
		if id == skipID {
			continue
		}
		receipt := filepath.Join(d, in.OperationID+".receipt.json")
		var existing OperationRecord
		if err := readJSON(receipt, &existing); err == nil {
			if err := validateOperationRecord(existing, in.OperationID); err != nil {
				return out, err
			}
			if !validReceipt(in, existing) {
				return out, errors.New("operation receipt does not match intent")
			}
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return out, err
		}
		if in.Kind == "policy" || in.Kind == "hold" {
			if len(in.Changes) != 1 || active != in.SourceHash {
				out.Ambiguous = append(out.Ambiguous, in.OperationID)
				continue
			}
			policy, pe := LoadProjectPolicy(dir, in.Changes[0].ProjectID)
			if pe != nil {
				return out, pe
			}
			status := "not_applied"
			result := ""
			if policy.Revision == in.PolicyRevision && policy.Reason == in.Reason && (in.Kind != "hold" || policy.Hold == in.DesiredHold) {
				status = "applied"
				result = active
			}
			if err := writeOperationReceipt(dir, in, status, result); err != nil {
				return out, err
			}
			out.Reconciled++
			continue
		}
		if in.Kind != "publish" && in.Kind != "restore" {
			out.Ambiguous = append(out.Ambiguous, in.OperationID)
			continue
		}
		status := "not_applied"
		result := ""
		if chain[in.TargetHash] {
			status = "applied"
			result = in.TargetHash
		} else if active != in.SourceHash {
			out.Ambiguous = append(out.Ambiguous, in.OperationID)
			continue
		}
		if err := writeOperationReceipt(dir, in, status, result); err != nil {
			return out, err
		}
		out.Reconciled++
	}
	sort.Strings(out.Ambiguous)
	if len(out.Ambiguous) > 0 {
		return out, ErrOperationsAmbiguous
	}
	return out, nil
}

func validateOperationRecord(r OperationRecord, id string) error {
	if r.OperationID != id || !sha256Pattern.MatchString(id) {
		return errors.New("operation record identity is invalid")
	}
	if r.SourceHash != "" && !sha256Pattern.MatchString(r.SourceHash) {
		return errors.New("operation source hash is invalid")
	}
	if r.TargetHash != "" && !sha256Pattern.MatchString(r.TargetHash) {
		return errors.New("operation target hash is invalid")
	}
	if r.ResultHash != "" && !sha256Pattern.MatchString(r.ResultHash) {
		return errors.New("operation result hash is invalid")
	}
	if r.Status != "intent" && r.Status != "applied" && r.Status != "not_applied" && r.Status != "restored" {
		return errors.New("operation status is invalid")
	}
	return validMetadata(r.Metadata)
}
func sameIntent(a, b OperationRecord) bool {
	a.Status = ""
	b.Status = ""
	a.ResultHash = ""
	b.ResultHash = ""
	a.CreatedAt = ""
	b.CreatedAt = ""
	return sameOperation(a, b)
}
func validReceipt(intent, receipt OperationRecord) bool {
	if !sameIntent(intent, receipt) {
		return false
	}
	switch receipt.Status {
	case "applied", "restored":
		return receipt.ResultHash != "" && receipt.ResultHash == intent.TargetHash
	case "not_applied":
		return receipt.ResultHash == ""
	default:
		return false
	}
}

func LoadProjectPolicy(dir, projectID string) (ProjectPolicy, error) {
	if !sha256Pattern.MatchString(projectID) {
		return ProjectPolicy{}, errors.New("project id is invalid")
	}
	p := filepath.Join(dir, policyDirName, projectID+".json")
	if err := checkDirTree(dir, false); err != nil {
		return ProjectPolicy{}, err
	}
	dirInfo, err := os.Lstat(filepath.Join(dir, policyDirName))
	if errors.Is(err, os.ErrNotExist) {
		return ProjectPolicy{ProjectID: projectID}, nil
	}
	if err != nil {
		return ProjectPolicy{}, err
	}
	if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || dirInfo.Mode().Perm()&0077 != 0 {
		return ProjectPolicy{}, errors.New("policy directory is unsafe or not private")
	}
	var x ProjectPolicy
	if err := readJSON(p, &x); errors.Is(err, os.ErrNotExist) {
		return ProjectPolicy{ProjectID: projectID}, nil
	} else if err != nil {
		return x, err
	}
	if x.ProjectID != projectID {
		return x, errors.New("policy identity mismatch")
	}
	return x, nil
}
func validMetadata(m PublishMetadata) error {
	if m.OperationID != "" && !sha256Pattern.MatchString(m.OperationID) {
		return errors.New("operation id metadata is invalid")
	}
	if m.Kind != "" && m.Kind != "manual" && m.Kind != "registration" && m.Kind != "maintenance" && m.Kind != "restore" && m.Kind != "policy" {
		return errors.New("publication kind is invalid")
	}
	for _, v := range []string{m.RunID, m.ProposalChecksum, m.Model, m.Rules, m.Reason} {
		if len(v) > 256 || strings.ContainsRune(v, '\x00') {
			return errors.New("publication metadata is invalid")
		}
	}
	if len(m.Reason) > 512 {
		return errors.New("publication reason is too long")
	}
	if m.ProposalChecksum != "" && !sha256Pattern.MatchString(m.ProposalChecksum) {
		return errors.New("proposal checksum is invalid")
	}
	return nil
}
