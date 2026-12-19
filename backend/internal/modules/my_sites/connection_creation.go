package my_sites

import (
	"crypto/sha256"
	"net/http"
	"sync"
)

type connectionCreationTarget struct {
	user, workspace, site, group string
	removingSite                 bool
}
type connectionCreationOperation struct{ user, workspace, operation string }

// Protect overlapping mutations in the shared backend Service. Network calls
// happen outside creationMutex, and protection ends after compensation.
func (s *Service) tryBeginConnectionCreation(user, workspace, site, group, operation string) (func(), error) {
	target := connectionCreationTarget{user: user, workspace: workspace, site: site, group: group}
	op := connectionCreationOperation{user, workspace, operation}
	s.creationMutex.Lock()
	if s.creationTargets[target] || s.creationTargets[connectionCreationTarget{user: user, workspace: workspace, site: site, removingSite: true}] || operation != "" && s.creationOperations[op] {
		s.creationMutex.Unlock()
		return nil, importFailure(ErrorImportInProgress, "validation", "local", "pending", http.StatusConflict, nil)
	}
	if s.creationTargets == nil {
		s.creationTargets = make(map[connectionCreationTarget]bool)
	}
	if s.creationOperations == nil {
		s.creationOperations = make(map[connectionCreationOperation]bool)
	}
	s.creationTargets[target] = true
	if operation != "" {
		s.creationOperations[op] = true
	}
	s.creationMutex.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.creationMutex.Lock()
			delete(s.creationTargets, target)
			if operation != "" {
				delete(s.creationOperations, op)
			}
			s.creationMutex.Unlock()
		})
	}, nil
}

// The full credential is never persisted or used as a log/operation identifier.
type connectionKeyUse struct {
	user   string
	digest [32]byte
}
type connectionAdminUse struct{ user, workspace, accountID string }

func (s *Service) tryBeginConnectionKeyUse(user, key string) (func(), error) {
	identity := connectionKeyUse{user: user, digest: sha256.Sum256([]byte(key))}
	s.creationMutex.Lock()
	defer s.creationMutex.Unlock()
	if s.creationKeys[identity] {
		return nil, importFailure(ErrorImportInProgress, "validation", "local", "pending", http.StatusConflict, nil)
	}
	if s.creationKeys == nil {
		s.creationKeys = make(map[connectionKeyUse]bool)
	}
	s.creationKeys[identity] = true
	var once sync.Once
	return func() {
		once.Do(func() { s.creationMutex.Lock(); defer s.creationMutex.Unlock(); delete(s.creationKeys, identity) })
	}, nil
}

func (s *Service) tryBeginConnectionAdminUse(user, workspace, accountID string) (func(), error) {
	identity := connectionAdminUse{user, workspace, accountID}
	s.creationMutex.Lock()
	defer s.creationMutex.Unlock()
	if s.creationAdmins[identity] {
		return nil, importFailure(ErrorImportInProgress, "validation", "local", "pending", http.StatusConflict, nil)
	}
	if s.creationAdmins == nil {
		s.creationAdmins = make(map[connectionAdminUse]bool)
	}
	s.creationAdmins[identity] = true
	var once sync.Once
	return func() {
		once.Do(func() { s.creationMutex.Lock(); defer s.creationMutex.Unlock(); delete(s.creationAdmins, identity) })
	}, nil
}
