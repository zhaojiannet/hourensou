package store

// Visit 是别的电脑打开一次页面。页面没有登录，只能记 IP 和浏览器发来的 User-Agent
type Visit struct {
	At   int64
	IP   string
	Path string
	UA   string
}

// Visitor 是一个 IP 的汇总：打开过几次，最近一次的时间、页面和浏览器
type Visitor struct {
	Last Visit
	N    int
}

func (s *Store) AddVisit(v Visit) error {
	if v.At == 0 {
		v.At = s.now()
	}
	_, err := s.db.Exec(`INSERT INTO visits (at, ip, path, ua) VALUES (?, ?, ?, ?)`, v.At, v.IP, v.Path, v.UA)
	return err
}

// Visitors 按最近一次打开的时间排，新的在前。
func (s *Store) Visitors() ([]Visitor, error) {
	rows, err := s.db.Query(`SELECT v.at, v.ip, v.path, v.ua, c.n FROM visits v
JOIN (SELECT ip, max(id) AS last, count(*) AS n FROM visits GROUP BY ip) c ON v.id = c.last
ORDER BY v.at DESC, v.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Visitor
	for rows.Next() {
		var v Visitor
		if err := rows.Scan(&v.Last.At, &v.Last.IP, &v.Last.Path, &v.Last.UA, &v.N); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Visits 返回打开记录，新的在前，跳过前 offset 条取 n 条；ip 不为空时只取这个 IP 的。
func (s *Store) Visits(ip string, n, offset int) ([]Visit, error) {
	rows, err := s.db.Query(`SELECT at, ip, path, ua FROM visits WHERE ? = '' OR ip = ?
ORDER BY at DESC, id DESC LIMIT ? OFFSET ?`, ip, ip, n, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Visit
	for rows.Next() {
		var v Visit
		if err := rows.Scan(&v.At, &v.IP, &v.Path, &v.UA); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// CountVisits 是打开记录的条数，ip 不为空时只数这个 IP 的。
func (s *Store) CountVisits(ip string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM visits WHERE ? = '' OR ip = ?`, ip, ip).Scan(&n)
	return n, err
}
