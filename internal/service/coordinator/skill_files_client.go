// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/skill"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// SkillFilesClient opens the stream of the files of one skill. The client
// that New returns implements it.
type SkillFilesClient interface {
	// FetchSkillFiles opens the stream on owner, the coordinator that owns
	// the attempt, or on any healthy coordinator when owner is empty.
	FetchSkillFiles(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.FetchSkillFilesRequest) (coordinatorv1.CoordinatorService_FetchSkillFilesClient, error)
}

var _ SkillFilesClient = (*clientImpl)(nil)

func (cli *clientImpl) FetchSkillFiles(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.FetchSkillFilesRequest) (coordinatorv1.CoordinatorService_FetchSkillFilesClient, error) {
	// A message above one chunk fails before it is decoded.
	limit := grpc.MaxCallRecvMsgSize(skillChunkMessageBytes)
	if !completeCoordinatorOwner(owner) {
		return openStreamWithFailover(cli, ctx, "skill files", func(ctx context.Context, client *client) (coordinatorv1.CoordinatorService_FetchSkillFilesClient, error) {
			return client.client.FetchSkillFiles(ctx, req, limit)
		})
	}
	var stream coordinatorv1.CoordinatorService_FetchSkillFilesClient
	err := cli.callOwner(ctx, owner, true, func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		var callErr error
		stream, callErr = client.client.FetchSkillFiles(ctx, req, limit)
		return callErr
	})
	if err != nil {
		return nil, err
	}
	return stream, nil
}

// NewSkillFiles returns the source of the skill files of one attempt of a
// run on a worker, and the func that removes the files it keeps. Each time a
// step asks for a skill, it asks the coordinator for the version that the
// skill has now, and names the versions that it keeps. It keeps each version
// that the coordinator sends in a folder that only the worker can write.
// run and claimToken prove the attempt that asks.
func NewSkillFiles(client SkillFilesClient, owner serviceregistry.HostInfo, run WorkerAttempt, claimToken string) (runctx.SkillFiles, func() error) {
	s := &skillFiles{
		client: client, owner: owner, run: run, claimToken: claimToken, timeout: skillTransferTimeout,
		lock: make(chan struct{}, 1), kept: make(map[string][]keptSkill),
	}
	return s, s.remove
}

type skillFiles struct {
	client     SkillFilesClient
	owner      serviceregistry.HostInfo
	run        WorkerAttempt
	claimToken string
	// timeout bounds the transfer of one skill.
	timeout time.Duration

	// lock serializes the fetches, and guards dir and kept.
	lock chan struct{}
	// dir holds a skills directory for each version that the coordinator
	// sent. It is created at the first fetch.
	dir string
	// kept are the versions of each skill that the coordinator sent, by
	// name, oldest first.
	kept map[string][]keptSkill
}

// keptSkill is a version of a skill that the worker keeps: the skills
// directory that holds it, and its hash.
type keptSkill struct {
	root string
	// hash covers the paths and bytes of the files, and version also the
	// execute bits that the coordinator sent.
	hash    string
	version string
}

func (s *skillFiles) SkillsDir(ctx context.Context, dagName, stepName, name string) (string, error) {
	if !skill.IsSafeFolderName(name) {
		return "", fmt.Errorf("the run names no valid skill %q", name)
	}
	select {
	case s.lock <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-s.lock }()
	if s.dir == "" {
		dir, err := os.MkdirTemp("", "dagu-skill-files-")
		if err != nil {
			return "", fmt.Errorf("skill %q: create the folder of the skill files: %w", name, err)
		}
		s.dir = dir
	}
	versions := s.kept[name]
	// The coordinator matches the last versions that the worker keeps; an
	// older one is sent again.
	var held []string
	for _, v := range versions[max(0, len(versions)-maxHeldSkillVersions):] {
		held = append(held, v.version)
	}
	root, err := os.MkdirTemp(s.dir, "version-")
	if err != nil {
		return "", fmt.Errorf("skill %q: create the folder of the skill files: %w", name, err)
	}
	live, executable, err := s.fetch(ctx, dagName, stepName, name, held, filepath.Join(root, name))
	if err != nil {
		return "", errors.Join(err, os.RemoveAll(root))
	}
	if live != "" {
		// The skill has a version that the worker keeps, which the step
		// reads after a check of its files.
		if err := os.RemoveAll(root); err != nil {
			return "", fmt.Errorf("skill %q: remove an empty folder of the skill files: %w", name, err)
		}
		return keptVersion(ctx, name, versions, live)
	}
	// The whole version is checked before a step reads any of it.
	sk, err := skill.NewStore(root).ReadValid(ctx, name)
	if err != nil {
		return "", errors.Join(fmt.Errorf("the files that the coordinator sent: %w", err), os.RemoveAll(root))
	}
	// The version takes the execute bits that the coordinator sent, which a
	// file system without them, such as on Windows, does not keep.
	s.kept[name] = append(versions, keptSkill{root: root, hash: sk.Hash, version: skillVersion(sk.Hash, executable)})
	return root, nil
}

// keptVersion returns the skills directory of the version of the skill name
// among the versions that the worker keeps, after a check of its files.
func keptVersion(ctx context.Context, name string, versions []keptSkill, version string) (string, error) {
	i := slices.IndexFunc(versions, func(v keptSkill) bool { return v.version == version })
	if i < 0 {
		return "", fmt.Errorf("skill %q: the coordinator named a version that the worker does not keep", name)
	}
	sk, err := skill.NewStore(versions[i].root).ReadValid(ctx, name)
	if err == nil && sk.Hash != versions[i].hash {
		err = fmt.Errorf("skill %q: the files that the worker keeps changed", name)
	}
	if err != nil {
		return "", err
	}
	return versions[i].root, nil
}

// fetch writes the files of the skill name that the coordinator sends into
// folder, and returns the paths of those with an execute bit. When the skill
// has one of the versions held, the coordinator sends no file, and fetch
// returns that version. A transfer that outlasts its timeout fails.
func (s *skillFiles) fetch(ctx context.Context, dagName, stepName, name string, held []string, folder string) (string, []string, error) {
	transferCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	digests, err := rawDigests(held)
	if err != nil {
		return "", nil, fmt.Errorf("skill %q: %w", name, err)
	}
	stream, err := s.client.FetchSkillFiles(transferCtx, s.owner, &coordinatorv1.FetchSkillFilesRequest{
		WorkerId: s.run.WorkerID, AttemptKey: s.run.AttemptKey, AttemptId: s.run.AttemptID, ClaimToken: s.claimToken,
		DagName: dagName, StepName: stepName, SkillName: name, SkillHashes: digests, ExecuteBitVersions: true,
	})
	var got streamedSkill
	if err == nil {
		got, err = writeSkillStream(stream, folder)
	}
	switch {
	case err == nil && got.held != "" && !slices.Contains(held, got.held):
		return "", nil, fmt.Errorf("skill %q: the coordinator named a version that the worker does not keep", name)
	case err == nil && got.files == 0 && got.held == "":
		return "", nil, fmt.Errorf("skill %q: the coordinator sent no file of the skill", name)
	case err == nil:
		return got.held, got.executable, nil
	// The stream can report the deadline before transferCtx records it.
	case ctx.Err() == nil && (errors.Is(transferCtx.Err(), context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded):
		return "", nil, fmt.Errorf("skill %q: the coordinator did not send the files within %s", name, s.timeout)
	}
	return "", nil, skillFilesError(name, err)
}

// rawDigests concatenates the raw SHA-256 digests of hashes, each a hash of
// a version of a skill.
func rawDigests(hashes []string) ([]byte, error) {
	digests := make([]byte, 0, len(hashes)*sha256.Size)
	for _, hash := range hashes {
		digest, err := hex.DecodeString(hash)
		if err != nil || len(digest) != sha256.Size {
			return nil, fmt.Errorf("the worker keeps a version %q that is not a SHA-256 digest", hash)
		}
		digests = append(digests, digest...)
	}
	return digests, nil
}

// remove removes the files that the source keeps.
func (s *skillFiles) remove() error {
	s.lock <- struct{}{}
	defer func() { <-s.lock }()
	if s.dir == "" {
		return nil
	}
	return os.RemoveAll(s.dir)
}

// streamedSkill is what a stream of the files of a skill carried: how many
// files it wrote and the paths of those with an execute bit, or the version
// that the worker holds in place of files.
type streamedSkill struct {
	files      int
	executable []string
	held       string
}

// writeSkillStream writes each file that the stream carries into folder.
// The coordinator is not trusted: a path must be one that a skill can hold,
// must not differ from another of the skill only by case or Unicode
// normalization, which a file system that ignores them would merge, and the
// files must stay within the limits of a skill.
func writeSkillStream(stream coordinatorv1.CoordinatorService_FetchSkillFilesClient, folder string) (streamedSkill, error) {
	var got streamedSkill
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return got, err
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return got, err
	}
	defer func() { _ = root.Close() }()
	spellings := make(map[string]string)
	var total int64
	for {
		head, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return got, nil
		}
		if err != nil {
			return got, err
		}
		if held := head.GetHeldHash(); held != "" {
			return streamedSkill{held: held}, heldEnd(stream, head, got.files)
		}
		rel, size := head.GetPath(), head.GetSize()
		if _, err := skill.CheckPath(rel); err != nil {
			return got, fmt.Errorf("the coordinator sent the path %q, which a skill cannot hold", rel)
		}
		if err := checkSpelling(spellings, rel); err != nil {
			return got, err
		}
		got.files, total = got.files+1, total+size
		switch {
		case got.files > skill.MaxFiles:
			return got, fmt.Errorf("the coordinator sent more than %d files", skill.MaxFiles)
		case size < 0 || size > skill.MaxFileBytes || total > skill.MaxTotalBytes:
			return got, fmt.Errorf("the coordinator sent files above the size limits of a skill")
		}
		content, err := newSkillContent(stream, head)
		if err != nil {
			return got, err
		}
		if err := writeSkillFile(root, rel, content, head.GetExecutable()); err != nil {
			return got, fmt.Errorf("file %s: %w", rel, err)
		}
		if head.GetExecutable() {
			got.executable = append(got.executable, rel)
		}
	}
}

// heldEnd checks that head, which names a held version, is the whole
// stream: it comes first, carries no file and ends the stream.
func heldEnd(stream coordinatorv1.CoordinatorService_FetchSkillFilesClient, head *coordinatorv1.SkillFileChunk, files int) error {
	if files > 0 || head.GetPath() != "" || head.GetSize() != 0 || len(head.GetData()) > 0 {
		return errSkillHeldWithFiles
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return errSkillHeldWithFiles
	}
	return nil
}

// checkSpelling refuses rel when it or one of its folders differs only by
// case or Unicode normalization from a path that spellings holds, and adds
// them to spellings.
func checkSpelling(spellings map[string]string, rel string) error {
	for i := 0; i <= len(rel); i++ {
		if i < len(rel) && rel[i] != '/' {
			continue
		}
		prefix := rel[:i]
		// The canonical caseless form: NFD, case folding, and NFD again.
		key := norm.NFD.String(cases.Fold().String(norm.NFD.String(prefix)))
		if seen, ok := spellings[key]; ok && seen != prefix {
			return fmt.Errorf("the coordinator sent the path %q, which differs from %q only by case or normalization", rel, seen)
		}
		spellings[key] = prefix
	}
	return nil
}

// writeSkillFile writes content, which ends at the size of the file, to a
// new file at rel, with the owner's execute bit when executable.
func writeSkillFile(root *os.Root, rel string, content *skillContent, executable bool) error {
	name := filepath.FromSlash(rel)
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	perm := os.FileMode(0o600)
	if executable {
		perm = 0o700
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, content)
	return errors.Join(err, f.Close())
}

var (
	errSkillFileShort  = errors.New("the coordinator ended the file before its size")
	errSkillFileLong   = errors.New("the coordinator sent more of the file than its size")
	errSkillChunkLarge = errors.New("the coordinator sent a chunk above its size limit")
	// errSkillHeldWithFiles refuses a stream that names a held version and
	// carries data.
	errSkillHeldWithFiles = errors.New("the coordinator sent files with a version that the worker holds")
)

// skillContent reads the content of one file from the chunks of a stream:
// the data of the chunk that starts it, then that of the chunks without a
// path that follow, until the file has its size.
type skillContent struct {
	stream coordinatorv1.CoordinatorService_FetchSkillFilesClient
	data   []byte
	// left is the size of the content that is still to come over the stream.
	left int64
}

func newSkillContent(stream coordinatorv1.CoordinatorService_FetchSkillFilesClient, head *coordinatorv1.SkillFileChunk) (*skillContent, error) {
	switch {
	case len(head.GetData()) > skillChunkBytes:
		return nil, errSkillChunkLarge
	case head.GetSize() < int64(len(head.GetData())):
		return nil, errSkillFileLong
	}
	return &skillContent{stream: stream, data: head.GetData(), left: head.GetSize() - int64(len(head.GetData()))}, nil
}

func (c *skillContent) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		if c.left == 0 {
			return 0, io.EOF
		}
		chunk, err := c.stream.Recv()
		switch {
		case errors.Is(err, io.EOF):
			return 0, errSkillFileShort
		case err != nil:
			return 0, err
		case chunk.GetHeldHash() != "":
			return 0, errSkillHeldWithFiles
		case chunk.GetPath() != "" || len(chunk.GetData()) == 0:
			return 0, errSkillFileShort
		case len(chunk.GetData()) > skillChunkBytes:
			return 0, errSkillChunkLarge
		case int64(len(chunk.GetData())) > c.left:
			return 0, errSkillFileLong
		}
		c.data = chunk.GetData()
		c.left -= int64(len(c.data))
	}
	n := copy(p, c.data)
	c.data = c.data[n:]
	return n, nil
}

// skillFilesError tells why the coordinator did not send the files of the
// skill name. An older coordinator does not know the call.
func skillFilesError(name string, err error) error {
	st, ok := status.FromError(err)
	switch {
	case !ok:
		return fmt.Errorf("skill %q: %w", name, err)
	case st.Code() == codes.Unimplemented:
		return fmt.Errorf("skill %q: the coordinator cannot send the files of a skill to a worker; upgrade the coordinator", name)
	case strings.Contains(st.Message(), strconv.Quote(name)):
		return errors.New(st.Message())
	}
	return fmt.Errorf("skill %q: %s", name, st.Message())
}
