package secret

import (
	"crypto/hmac"
	"crypto/sha256"
)

// Per-process tags are produced only during existing vault writes and integrity
// checks. No stable identifier, additional secret reads or plaintext API.
func (v *MemoryVault) comparisonTag(value []byte) (tag [sha256.Size]byte) {
	if len(value) == 0 {
		return tag
	}
	mac := hmac.New(sha256.New, v.comparisonKey[:])
	mac.Write(value)
	mac.Sum(tag[:0])
	return tag
}

type comparisonStore interface {
	equalityClasses(refs []string) []int
}

// EqualityClasses labels each reference by the 1-based position of its first
// match in this call. A zero marks a missing or unsupported reference.
func (m *Manager) EqualityClasses(refs []string) []int {
	if m != nil {
		if v, ok := m.store.(comparisonStore); ok {
			return v.equalityClasses(refs)
		}
	}
	return make([]int, len(refs))
}

func (v *FileVault) equalityClasses(refs []string) []int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.inner.equalityClasses(refs)
}

func (v *MemoryVault) equalityClasses(refs []string) []int {
	v.mu.RLock()
	defer v.mu.RUnlock()
	first := make(map[[sha256.Size]byte]int)
	labels := make([]int, len(refs))
	for i, id := range refs {
		tag := v.byID[id].tag
		if tag == ([sha256.Size]byte{}) {
			continue
		}
		if first[tag] == 0 {
			first[tag] = i + 1
		}
		labels[i] = first[tag]
	}
	return labels
}
