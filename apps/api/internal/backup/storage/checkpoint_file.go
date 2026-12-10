package storage

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"golang.org/x/crypto/hkdf"
)

var errCheckpointFile = errors.New("private upload checkpoint unavailable, invalid or already in use")

const checkpointIndexMarker = "index-v1\n"

// FileCheckpointStore keeps CLI upload sessions encrypted, with an OS process
// lock for the whole invocation. A dead process releases the lock automatically;
// there is no unsafe age-based lock stealing or plaintext session file.
type FileCheckpointStore struct {
	lifecycle sync.RWMutex // 阻止 Close 与正在进行的读写并发
	mu        sync.Mutex   // 保护 known 与 idLocks
	indexMu   sync.Mutex   // 串行发布 namespace 索引
	root      *os.Root
	lock      *os.File
	cipher    cipher.AEAD
	namespace string
	known     map[string]bool
	idLocks   map[string]*checkpointIDLock
}

type checkpointIDLock struct {
	mu   sync.Mutex
	refs int
}

func OpenFileCheckpointStore(directory, namespace string, key []byte) (*FileCheckpointStore, error) {
	if !identifierPattern.MatchString(namespace) || len(key) != 32 {
		return nil, errCheckpointFile
	}
	directory, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, errCheckpointFile
	}
	directory, err = filepath.Abs(directory)
	if err != nil {
		return nil, errCheckpointFile
	}
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() || !checkpointPrivateDirectory(info) {
		return nil, errCheckpointFile
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, errCheckpointFile
	}
	fail := func() (*FileCheckpointStore, error) { root.Close(); return nil, errCheckpointFile }
	openedDirectory, err := root.Stat(".")
	if err != nil || !openedDirectory.IsDir() || !os.SameFile(info, openedDirectory) || !checkpointPrivateDirectory(openedDirectory) {
		return fail()
	}
	name := ".blue-mail-" + namespace + ".lock"
	lockInfo, lockErr := root.Lstat(name)
	if lockErr == nil && !lockInfo.Mode().IsRegular() || lockErr != nil && !errors.Is(lockErr, os.ErrNotExist) {
		return fail()
	}
	lock, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fail()
	}
	opened, err := lock.Stat()
	current, pathErr := root.Lstat(name)
	if err != nil || pathErr != nil || !current.Mode().IsRegular() || !os.SameFile(opened, current) || checkpointLock(lock) != nil {
		lock.Close()
		return fail()
	}
	if _, err := lock.Seek(0, io.SeekStart); err != nil {
		lock.Close()
		return fail()
	}
	marker, err := io.ReadAll(io.LimitReader(lock, int64(len(checkpointIndexMarker)+1)))
	if err != nil {
		lock.Close()
		return fail()
	}
	derived := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, key, nil, []byte("blue-mail/backup/upload-checkpoints/v1/"+namespace)), derived); err != nil {
		lock.Close()
		return fail()
	}
	block, err := aes.NewCipher(derived)
	clear(derived)
	if err != nil {
		lock.Close()
		return fail()
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		lock.Close()
		return fail()
	}
	store := &FileCheckpointStore{root: root, lock: lock, cipher: aead, namespace: namespace, known: map[string]bool{}, idLocks: map[string]*checkpointIDLock{}}
	indexInitialized := string(marker) == checkpointIndexMarker
	if err := store.loadIndex(!indexInitialized); err != nil {
		store.Close()
		return nil, errCheckpointFile
	}
	if !indexInitialized {
		if err := store.markIndexInitialized(); err != nil {
			store.Close()
			return nil, errCheckpointFile
		}
	}
	return store, nil
}

func (s *FileCheckpointStore) Close() error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	if s.root == nil {
		return nil
	}
	err := s.lock.Close()
	closeErr := s.root.Close()
	s.root, s.lock, s.cipher = nil, nil, nil
	if err != nil || closeErr != nil {
		return errCheckpointFile
	}
	return nil
}

func (s *FileCheckpointStore) lockID(id string) func() {
	s.mu.Lock()
	entry := s.idLocks[id]
	if entry == nil {
		entry = &checkpointIDLock{}
		s.idLocks[id] = entry
	}
	entry.refs++
	s.mu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(s.idLocks, id)
		}
		s.mu.Unlock()
	}
}

func (s *FileCheckpointStore) name(id string) (string, []byte, error) {
	if s.root == nil || !identifierPattern.MatchString(id) {
		return "", nil, errCheckpointFile
	}
	aad := []byte("blue-mail-upload-checkpoint-v1\x00" + s.namespace + "\x00" + id)
	hash := sha256.Sum256(aad)
	return "checkpoint-" + hex.EncodeToString(hash[:]) + ".bin", aad, nil
}

func (s *FileCheckpointStore) Load(ctx context.Context, id string) (*Checkpoint, error) {
	s.lifecycle.RLock()
	defer s.lifecycle.RUnlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	name, aad, err := s.name(id)
	if err != nil {
		return nil, err
	}
	unlock := s.lockID(id)
	defer unlock()
	plain, err := s.readPlain(ctx, name, aad)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	known := s.known[id]
	s.mu.Unlock()
	if plain == nil {
		if known {
			return nil, errCheckpointFile
		}
		return nil, nil
	}
	defer clear(plain)
	if !known {
		// 崩溃可能发生在密文落盘之后、索引提交之前；回滚删除失败也会留下同样的孤儿文件。
		// 索引没有记录就无法安全恢复这个 id，但把它当成不存在，后续 Save 可以重新登记并复用该目标。
		return nil, nil
	}
	var value Checkpoint
	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&value) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errCheckpointFile
	}
	return &value, nil
}

func (s *FileCheckpointStore) readPlain(ctx context.Context, name string, aad []byte) ([]byte, error) {
	info, err := s.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errCheckpointFile
	}
	file, err := s.root.Open(name)
	if err != nil {
		return nil, errCheckpointFile
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(opened, info) {
		return nil, errCheckpointFile
	}
	data, err := io.ReadAll(io.LimitReader(contextReader{ctx, file}, (1<<20)+1))
	n := s.cipher.NonceSize()
	if err != nil || len(data) > 1<<20 || len(data) < n+s.cipher.Overhead() {
		return nil, errCheckpointFile
	}
	plain, err := s.cipher.Open(nil, data[:n], data[n:], aad)
	if err != nil {
		return nil, errCheckpointFile
	}
	return plain, nil
}

func (s *FileCheckpointStore) Save(ctx context.Context, id string, value Checkpoint) error {
	s.lifecycle.RLock()
	defer s.lifecycle.RUnlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	name, aad, err := s.name(id)
	if err != nil {
		return err
	}
	unlock := s.lockID(id)
	defer unlock()
	plain, err := json.Marshal(value)
	if err != nil || len(plain) > 900<<10 {
		return errCheckpointFile
	}
	defer clear(plain)
	s.mu.Lock()
	first := !s.known[id]
	if first {
		if len(s.known) >= 64 {
			s.mu.Unlock()
			return errCheckpointFile
		}
	}
	s.mu.Unlock()
	if !first {
		if _, err := s.root.Lstat(name); err != nil {
			return errCheckpointFile // A recorded checkpoint must not silently restart.
		}
	}
	// 先落密文再登记索引。反过来一旦 writePlain 失败（或进程崩溃），索引里就留下
	// 一个没有文件的 id，Load 会永久返回 errCheckpointFile，这个目标的上传从此失败。
	if err := s.writePlain(ctx, name, aad, plain); err != nil {
		return err
	}
	if !first {
		return nil
	}
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	s.mu.Lock()
	if s.known[id] {
		first = false
	} else if len(s.known) >= 64 {
		s.mu.Unlock()
		return errors.Join(errCheckpointFile, s.root.Remove(name))
	} else {
		s.known[id] = true
	}
	s.mu.Unlock()
	if !first {
		return nil
	}
	if err := s.saveIndex(ctx); err != nil {
		// 索引没记住就不能留文件：残留的孤儿文件虽然可以在下次 Save 时重建，
		// 但仍会占空间，而且清理失败必须和索引错误一起上报。
		s.mu.Lock()
		delete(s.known, id)
		s.mu.Unlock()
		return errors.Join(err, s.root.Remove(name))
	}
	return nil
}

func (s *FileCheckpointStore) writePlain(ctx context.Context, name string, aad, plain []byte) error {
	// 临时文件的创建、写入、fsync 和 rename 错误保留原样，让调用方区分可重试的
	// 瞬时 I/O 故障与确定性的检查点损坏（errCheckpointFile）。
	nonce := make([]byte, s.cipher.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return errCheckpointFile
	}
	data := s.cipher.Seal(nonce, nonce, plain, aad)
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return errCheckpointFile
	}
	temporary := ".checkpoint-" + hex.EncodeToString(random[:]) + ".partial"
	file, err := s.root.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer s.root.Remove(temporary)
	defer file.Close()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if info, err := s.root.Lstat(name); err == nil && !info.Mode().IsRegular() || err != nil && !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return errCheckpointFile
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := checkpointReplace(s.root, temporary, name); err != nil {
		return err
	}
	return nil
}

type checkpointIndex struct {
	Version int      `json:"version"`
	IDs     []string `json:"ids"`
}

func (s *FileCheckpointStore) indexName() (string, []byte) {
	aad := []byte("blue-mail-upload-checkpoint-index-v1\x00" + s.namespace)
	hash := sha256.Sum256(aad)
	return "checkpoint-" + hex.EncodeToString(hash[:]) + ".index", aad
}

func (s *FileCheckpointStore) markIndexInitialized() error {
	if _, err := s.lock.Seek(0, io.SeekStart); err != nil {
		return errCheckpointFile
	}
	if err := s.lock.Truncate(0); err != nil {
		return errCheckpointFile
	}
	if _, err := io.WriteString(s.lock, checkpointIndexMarker); err != nil {
		return errCheckpointFile
	}
	if err := s.lock.Sync(); err != nil {
		return errCheckpointFile
	}
	return nil
}

// 锁文件在 Close 后仍保留，不能用它的存在与否判断 namespace 是否已初始化。
// 只有索引初始化成功后写入的标记才能证明 namespace 曾经可用；初始化失败或
// 进程崩溃不会留下标记，因此可以安全地重试创建空索引。
func (s *FileCheckpointStore) loadIndex(mayInitialize bool) error {
	name, aad := s.indexName()
	plain, err := s.readPlain(context.Background(), name, aad)
	if err != nil {
		return err
	}
	if plain == nil {
		if !mayInitialize {
			return errCheckpointFile
		}
		return s.saveIndex(context.Background())
	}
	defer clear(plain)
	var index checkpointIndex
	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&index) != nil || decoder.Decode(new(any)) != io.EOF || index.Version != 1 || len(index.IDs) > 64 {
		return errCheckpointFile
	}
	for _, id := range index.IDs {
		if !identifierPattern.MatchString(id) || s.known[id] {
			return errCheckpointFile
		}
		s.known[id] = true
	}
	return nil
}

func (s *FileCheckpointStore) saveIndex(ctx context.Context) error {
	s.mu.Lock()
	ids := []string{}
	for id := range s.known {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	sort.Strings(ids)
	plain, err := json.Marshal(checkpointIndex{Version: 1, IDs: ids})
	if err != nil {
		return errCheckpointFile
	}
	defer clear(plain)
	name, aad := s.indexName()
	return s.writePlain(ctx, name, aad, plain)
}
