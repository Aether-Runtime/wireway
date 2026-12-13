package store

func (s *Store) ReserveDelivery(identity, eventID string) bool {
	return s.exec("INSERT OR IGNORE INTO delivered VALUES(?,?)", identity, eventID) > 0
}

func (s *Store) RemoveSubscription(id string) bool {
	return s.exec("DELETE FROM subs WHERE id=?", id) > 0
}

func (s *Store) Subscriptions() []string {
	return s.column("SELECT record FROM subs ORDER BY rowid")
}

func (s *Store) SubscriptionID(identity string) string {
	return s.one("SELECT id FROM subs WHERE identity=?", identity)
}

func (s *Store) SaveSubscription(id, identity string, record []byte) {
	s.exec("INSERT INTO subs VALUES(?,?,?)", id, identity, record)
}

func (s *Store) RekeySubscription(id, identity string, record []byte) {
	s.exec("UPDATE subs SET identity=?,record=? WHERE id=?", identity, record, id)
}

func (s *Store) RekeyDeliveries(previous, identity string) {
	s.exec("UPDATE OR REPLACE delivered SET identity=? WHERE identity=?", identity, previous)
}
