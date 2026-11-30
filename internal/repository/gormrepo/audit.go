package gormrepo

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/necly/services/internal/domain"
	"github.com/necly/services/internal/service"
)

type AuditRepository interface {
	ListAuditLogs(ctx context.Context, filter service.AuditLogFilter, page, perPage int) ([]domain.AuditLog, int64, error)
	CreateAuditLog(ctx context.Context, log *domain.AuditLog) error
}

func (s *Store) ListAuditLogs(ctx context.Context, filter service.AuditLogFilter, page, perPage int) ([]domain.AuditLog, int64, error) {
	if page < 1 {
		page = 1
	}
	if perPage < 1 || perPage > 200 {
		perPage = 50
	}
	query := s.db.WithContext(ctx).Model(&domain.AuditLog{}).Preload("ActorUser")
	if filter.UserID != "" {
		query = query.Where("actor_user_id = ?", filter.UserID)
	}
	if filter.Action != "" {
		query = query.Where("action = ?", filter.Action)
	}
	if filter.Entity != "" {
		query = query.Where("resource_type = ?", filter.Entity)
	}
	if filter.EntityID != "" {
		query = query.Where("resource_id = ?", filter.EntityID)
	}
	if filter.FromDate != "" {
		if t, err := time.Parse("2006-01-02", filter.FromDate); err == nil {
			query = query.Where("created_at >= ?", t)
		}
	}
	if filter.ToDate != "" {
		if t, err := time.Parse("2006-01-02", filter.ToDate); err == nil {
			query = query.Where("created_at <= ?", t)
		}
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count audit logs: %w", err)
	}
	var logs []domain.AuditLog
	offset := (page - 1) * perPage
	// ip_address is nullable in the schema but the DTO keeps it as a string;
	// COALESCE avoids a Scan error on historical rows. resource_id stays
	// nullable so "no resource" is distinguishable from an empty identifier.
	if err := query.
		Select("audit_logs.id, audit_logs.actor_user_id, audit_logs.action, audit_logs.resource_type, audit_logs.resource_id, COALESCE(audit_logs.ip_address, '') AS ip_address, audit_logs.metadata, audit_logs.created_at").
		Order("created_at DESC").Offset(offset).Limit(perPage).Find(&logs).Error; err != nil {
		return nil, 0, fmt.Errorf("list audit logs: %w", err)
	}
	return logs, total, nil
}

func (s *Store) CreateAuditLog(ctx context.Context, log *domain.AuditLog) error {
	log.ID = uuid.NewString()
	log.CreatedAt = s.nowUTC()
	return s.db.WithContext(ctx).Create(log).Error
}

// Record implements service.AuditWriter. The auth service depends on that small
// interface rather than on this store, so the audit trail can be recorded from
// the middle of a sign-in without dragging the repository into the domain layer.
func (s *Store) Record(ctx context.Context, entry service.AuditEntry) {
	var actor *string
	if entry.ActorUserID != "" {
		// actor_user_id is a uuid column, so a non-user actor such as
		// "system:webhook" cannot be stored there at all: the insert failed
		// with 22P02 and the audit row was silently lost. Keep the identity in
		// metadata instead of dropping the event.
		if _, err := uuid.Parse(entry.ActorUserID); err == nil {
			id := entry.ActorUserID
			actor = &id
		} else {
			if entry.Metadata == nil {
				entry.Metadata = make(map[string]any, 1)
			}
			if _, exists := entry.Metadata["actor_ref"]; !exists {
				entry.Metadata["actor_ref"] = entry.ActorUserID
			}
		}
	}
	var resourceID *string
	if entry.ResourceID != "" {
		id := entry.ResourceID
		resourceID = &id
	}
	var metadata []byte
	if len(entry.Metadata) > 0 {
		encoded, err := json.Marshal(entry.Metadata)
		if err != nil {
			log.Printf("audit: encoding metadata for %s failed: %v", entry.Action, err)
		} else {
			metadata = encoded
		}
	}
	err := s.CreateAuditLog(ctx, &domain.AuditLog{
		ActorUserID:  actor,
		Action:       entry.Action,
		ResourceType: entry.Resource,
		ResourceID:   resourceID,
		IPAddress:    entry.IPAddress,
		Metadata:     metadata,
	})
	if err != nil {
		// A failed audit write must never break the request it describes.
		log.Printf("audit: recording %s failed: %v", entry.Action, err)
	}
}
