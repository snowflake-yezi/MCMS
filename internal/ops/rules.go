package ops

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

var validRuleActions = []string{"move_junk", "move_archive", "move_trash", "mark_read", "star"}

type ruleCache struct {
	mu         sync.Mutex
	enabled    []MailRule
	expires    time.Time
	generation uint64
}

func (c *ruleCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.expires = time.Time{}
}

func (s *Store) enabledRules(ctx context.Context) ([]MailRule, error) {
	c := &s.rules
	c.mu.Lock()
	if time.Now().Before(c.expires) {
		rules := c.enabled
		c.mu.Unlock()
		return rules, nil
	}
	generation := c.generation
	c.mu.Unlock()
	rules, err := s.ListRules(ctx)
	if err != nil {
		return nil, err
	}
	rules = slices.DeleteFunc(rules, func(rule MailRule) bool { return !rule.Enabled })
	c.mu.Lock()
	defer c.mu.Unlock()
	// A write racing the query must not repopulate the invalidated cache.
	if generation == c.generation {
		c.enabled = rules
		c.expires = time.Now().Add(30 * time.Second)
	}
	return rules, nil
}

type MailRule struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	Priority       int        `json:"priority"`
	Enabled        bool       `json:"enabled"`
	DomainFilter   string     `json:"domainFilter"`
	MailboxFilter  string     `json:"mailboxFilter"`
	FromPattern    string     `json:"fromPattern"`
	SubjectPattern string     `json:"subjectPattern"`
	HasAttachments *bool      `json:"hasAttachments"`
	Action         string     `json:"action"`
	ActionValue    string     `json:"actionValue"`
	MatchCount     int64      `json:"matchCount"`
	LastMatchedAt  *time.Time `json:"lastMatchedAt,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
}

type RuleInput struct {
	Name           string `json:"name"`
	Priority       int    `json:"priority"`
	Enabled        *bool  `json:"enabled"`
	DomainFilter   string `json:"domainFilter"`
	MailboxFilter  string `json:"mailboxFilter"`
	FromPattern    string `json:"fromPattern"`
	SubjectPattern string `json:"subjectPattern"`
	HasAttachments *bool  `json:"hasAttachments"`
	Action         string `json:"action"`
	ActionValue    string `json:"actionValue"`
}

type RuleSample struct {
	Mailbox        string `json:"mailbox"`
	From           string `json:"from"`
	Subject        string `json:"subject"`
	HasAttachments bool   `json:"hasAttachments"`
}

func validateRuleInput(in *RuleInput) error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 80 {
		return errors.New("规则名称长度需在 1–80 个字符之间")
	}
	if in.Priority < 1 || in.Priority > 9999 {
		in.Priority = 100
	}
	in.DomainFilter = strings.ToLower(strings.TrimSpace(in.DomainFilter))
	in.MailboxFilter = strings.ToLower(strings.TrimSpace(in.MailboxFilter))
	in.FromPattern = strings.TrimSpace(in.FromPattern)
	in.SubjectPattern = strings.TrimSpace(in.SubjectPattern)
	in.Action = strings.ToLower(strings.TrimSpace(in.Action))
	in.ActionValue = strings.TrimSpace(in.ActionValue)
	if !slices.Contains(validRuleActions, in.Action) {
		return errors.New("不支持的规则动作，可选：move_junk / move_archive / move_trash / mark_read / star")
	}
	if in.DomainFilter == "" && in.MailboxFilter == "" && in.FromPattern == "" && in.SubjectPattern == "" && in.HasAttachments == nil {
		return errors.New("请至少配置一项匹配条件（域名、邮箱、发件人、主题或附件状态）")
	}
	return nil
}

func (r MailRule) Matches(sample RuleSample) bool {
	if !r.Enabled {
		return false
	}
	mb := strings.ToLower(strings.TrimSpace(sample.Mailbox))
	_, dom, _ := strings.Cut(mb, "@")
	if r.DomainFilter != "" && dom != r.DomainFilter {
		return false
	}
	if r.MailboxFilter != "" && mb != r.MailboxFilter {
		return false
	}
	if r.FromPattern != "" && !strings.Contains(strings.ToLower(sample.From), strings.ToLower(r.FromPattern)) {
		return false
	}
	if r.SubjectPattern != "" && !strings.Contains(strings.ToLower(sample.Subject), strings.ToLower(r.SubjectPattern)) {
		return false
	}
	if r.HasAttachments != nil && sample.HasAttachments != *r.HasAttachments {
		return false
	}
	return true
}

func (s *Store) ListRules(ctx context.Context) ([]MailRule, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, priority, enabled, domain_filter, mailbox_filter, from_pattern, subject_pattern,
		       has_attachments, action, action_value, match_count, last_matched_at, created_at, updated_at
		FROM mcms_mail_rule ORDER BY priority ASC, created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MailRule{}
	for rows.Next() {
		var r MailRule
		if err := rows.Scan(&r.ID, &r.Name, &r.Priority, &r.Enabled, &r.DomainFilter, &r.MailboxFilter, &r.FromPattern, &r.SubjectPattern,
			&r.HasAttachments, &r.Action, &r.ActionValue, &r.MatchCount, &r.LastMatchedAt, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) CountEnabledRules(ctx context.Context) (int, error) {
	var c int
	err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM mcms_mail_rule WHERE enabled = true`).Scan(&c)
	return c, err
}

func (s *Store) CreateRule(ctx context.Context, in RuleInput) (MailRule, error) {
	if err := validateRuleInput(&in); err != nil {
		return MailRule{}, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	id := randomID("rul_", 8)
	var r MailRule
	err := s.pool.QueryRow(ctx, `
		INSERT INTO mcms_mail_rule (id, name, priority, enabled, domain_filter, mailbox_filter, from_pattern, subject_pattern, has_attachments, action, action_value)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		RETURNING id, name, priority, enabled, domain_filter, mailbox_filter, from_pattern, subject_pattern,
		          has_attachments, action, action_value, match_count, last_matched_at, created_at, updated_at`,
		id, in.Name, in.Priority, enabled, in.DomainFilter, in.MailboxFilter, in.FromPattern, in.SubjectPattern, in.HasAttachments, in.Action, in.ActionValue,
	).Scan(&r.ID, &r.Name, &r.Priority, &r.Enabled, &r.DomainFilter, &r.MailboxFilter, &r.FromPattern, &r.SubjectPattern,
		&r.HasAttachments, &r.Action, &r.ActionValue, &r.MatchCount, &r.LastMatchedAt, &r.CreatedAt, &r.UpdatedAt)
	if err == nil {
		s.rules.invalidate()
	}
	return r, err
}

func (s *Store) UpdateRule(ctx context.Context, id string, in RuleInput) (MailRule, error) {
	if err := validateRuleInput(&in); err != nil {
		return MailRule{}, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	var r MailRule
	err := s.pool.QueryRow(ctx, `
		UPDATE mcms_mail_rule
		SET name=$2, priority=$3, enabled=$4, domain_filter=$5, mailbox_filter=$6, from_pattern=$7, subject_pattern=$8,
		    has_attachments=$9, action=$10, action_value=$11, updated_at=now()
		WHERE id=$1
		RETURNING id, name, priority, enabled, domain_filter, mailbox_filter, from_pattern, subject_pattern,
		          has_attachments, action, action_value, match_count, last_matched_at, created_at, updated_at`,
		id, in.Name, in.Priority, enabled, in.DomainFilter, in.MailboxFilter, in.FromPattern, in.SubjectPattern, in.HasAttachments, in.Action, in.ActionValue,
	).Scan(&r.ID, &r.Name, &r.Priority, &r.Enabled, &r.DomainFilter, &r.MailboxFilter, &r.FromPattern, &r.SubjectPattern,
		&r.HasAttachments, &r.Action, &r.ActionValue, &r.MatchCount, &r.LastMatchedAt, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return MailRule{}, ErrNotFound
	}
	if err == nil {
		s.rules.invalidate()
	}
	return r, err
}

func (s *Store) DeleteRule(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM mcms_mail_rule WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	s.rules.invalidate()
	return nil
}

func (s *Store) MatchRules(ctx context.Context, sample RuleSample) ([]MailRule, error) {
	all, err := s.enabledRules(ctx)
	if err != nil {
		return nil, err
	}
	matched := []MailRule{}
	for _, r := range all {
		if r.Matches(sample) {
			if r.HasAttachments != nil {
				v := *r.HasAttachments
				r.HasAttachments = &v
			}
			if r.LastMatchedAt != nil {
				v := *r.LastMatchedAt
				r.LastMatchedAt = &v
			}
			matched = append(matched, r)
		}
	}
	return matched, nil
}

func (s *Store) RecordRuleMatch(ctx context.Context, id string) {
	_, _ = s.pool.Exec(ctx, `UPDATE mcms_mail_rule SET match_count = match_count + 1, last_matched_at = now() WHERE id=$1`, id)
}
