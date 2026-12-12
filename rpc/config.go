package rpc

import (
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func (s *Server) configStore(cmd command) (*settings.Store, bool) {
	if s.settings == nil {
		s.respondError(cmd, ErrNoSettings)
		return nil, false
	}
	return s.settings, true
}

func (s *Server) getConfig(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	entries, err := store.Entries()
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	statuses, err := store.SecretStatuses()
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	list := make([]configEntryData, 0, len(entries))
	for _, entry := range entries {
		list = append(list, configEntryData{
			Key:    entry.Key,
			Value:  entry.Value,
			Source: entry.Source.String(),
			Apply:  entry.Apply.String(),
		})
	}
	s.respondOK(cmd, configData{Entries: list, Secrets: statuses})
}

func (s *Server) setConfig(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	key, err := requireKey(cmd)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	if err := store.Set(key, cmd.Value); err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondEntry(cmd, store, key)
}

func (s *Server) unsetConfig(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	key, err := requireKey(cmd)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	if err := store.Unset(key); err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondEntry(cmd, store, key)
}

func (s *Server) setSecret(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	name, err := requireName(cmd)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	if err := store.SetSecret(name, cmd.Value); err != nil {
		s.respondError(cmd, err)
		return
	}
	_, hint := store.SecretStatus(name)
	s.respondOK(cmd, secretData{Name: name, Status: hint})
}

func (s *Server) deleteSecret(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	name, err := requireName(cmd)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	if err := store.DeleteSecret(name); err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, secretData{Name: name})
}

func (s *Server) getModelConfig(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, modelConfigData{Doc: string(doc)})
}

func (s *Server) setModelConfig(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	if err := store.SetModelConfig([]byte(cmd.Value)); err != nil {
		s.respondError(cmd, err)
		return
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, modelConfigData{Doc: string(doc)})
}

func (s *Server) respondEntry(cmd command, store *settings.Store, key string) {
	entry, err := store.Get(key)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, configEntryData{
		Key:    entry.Key,
		Value:  entry.Value,
		Source: entry.Source.String(),
		Apply:  entry.Apply.String(),
	})
}

func requireKey(cmd command) (string, error) {
	key := strings.TrimSpace(cmd.Key)
	if key == "" {
		return "", ErrNoKey
	}
	return key, nil
}

func requireName(cmd command) (string, error) {
	name := strings.TrimSpace(cmd.Name)
	if name == "" {
		return "", ErrNoSecretName
	}
	return name, nil
}
