package panel

import (
	"database/sql"
	"errors"
)

// Retire the removed provider once, including credentials and saved requests.
// Keep user-created playlists themselves, with their remaining playable tracks.
func (s *Store) removeRetiredMusicSource() error {
	const migration = "remove_netease_20261020"
	var done string
	err := s.DB.QueryRow("SELECT name FROM workspace_migrations WHERE name=?", migration).Scan(&done)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT DISTINCT playlist_id FROM music_playlist_tracks WHERE json_extract(track,'$.reference.provider')='netease'`)
	if err != nil {
		return err
	}
	var affected []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		affected = append(affected, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, statement := range []string{
		`DELETE FROM music_accounts WHERE provider='netease'`,
		`DELETE FROM music_library WHERE provider='netease'`,
		`UPDATE music_playlists SET revision=revision+1 WHERE id IN (SELECT playlist_id FROM music_playlist_tracks WHERE json_extract(track,'$.reference.provider')='netease')`,
		`DELETE FROM music_playlist_tracks WHERE json_extract(track,'$.reference.provider')='netease'`,
		`UPDATE music_playlists SET source_url='',revision=revision+1 WHERE source_url LIKE '%music.163.com/%'`,
	} {
		if _, err = tx.Exec(statement); err != nil {
			return err
		}
	}
	for _, id := range affected {
		if _, err = tx.Exec(`WITH ranked AS MATERIALIZED (SELECT id,row_number() OVER (ORDER BY position,rowid)-1 AS ordinal FROM music_playlist_tracks WHERE playlist_id=?) UPDATE music_playlist_tracks SET position=(SELECT ordinal FROM ranked WHERE ranked.id=music_playlist_tracks.id) WHERE playlist_id=?`, id, id); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE bot_playback_settings SET settings=json_set(settings,'$.startup_playlist_id','','$.startup_playlist_name','') WHERE json_extract(settings,'$.startup_playlist_id')=? AND NOT EXISTS (SELECT 1 FROM music_playlist_tracks WHERE playlist_id=?)`, id, id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("INSERT INTO workspace_migrations VALUES(?)", migration); err != nil {
		return err
	}
	return tx.Commit()
}
