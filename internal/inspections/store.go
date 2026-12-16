// Package inspections реализует осмотр контейнера с фото в одной транзакции
// командного gateway и приватное хранение фото осмотров.
package inspections

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
	"kudabox/internal/photos"
)

// Стабильные ошибки осмотра для HTTP-маршрутов и повторов операции.
var (
	ErrNotFound          = errors.New("inspections: not found")
	ErrInvalid           = errors.New("inspections: invalid input")
	ErrOperationConflict = errors.New("inspections: operation_id payload mismatch")
	ErrSurveyConflict    = errors.New("inspections: survey is not allowed for current container state")
)

// CommandCheck выполняет проверку внутри транзакции под блокировкой контейнера.
type CommandCheck func(ctx context.Context, tx *containers.Tx, locked containers.Container) error

// SurveyOptions задаёт проверки веб-формы внутри транзакции.
type SurveyOptions struct {
	// BeforeWrite проверяет права и доступ к контейнеру до replay и проверок состояния.
	BeforeWrite CommandCheck
	// CheckFresh проверяет optimistic version только для нового осмотра (не для replay).
	CheckFresh CommandCheck
}

// Survey описывает сохранённый осмотр вместе с его фото.
type Survey struct {
	ID            int64
	ContainerID   int64
	ReturnEventID int64
	Verdict       string
	DamageType    string
	CedexCode     string
	Description   string
	AuthorID      int64
	CreatedAt     time.Time

	PhotoID     int64
	StoredPath  string
	Mime        string
	SizeBytes   int64
	OperationID string
	PayloadHash string
}

// Store выполняет осмотры через общий командный gateway.
type Store struct {
	pool           *pgxpool.Pool
	gateway        *containers.Gateway
	containerStore *containers.Store
	photos         *photos.Store
}

// NewStore создаёт хранилище осмотров и подключает проверку ссылок на фото в БД.
func NewStore(pool *pgxpool.Pool, gateway *containers.Gateway, containerStore *containers.Store, photoStore *photos.Store) *Store {
	if containerStore == nil && pool != nil {
		containerStore = containers.NewStore(pool)
	}
	if gateway == nil && pool != nil {
		gateway = containers.NewGateway(pool, containerStore)
	}
	if photoStore != nil && pool != nil {
		photoStore.SetReferenceChecker(func(storedPath string) (bool, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var exists bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM photos WHERE stored_path = $1)`, storedPath).Scan(&exists); err != nil {
				return false, err
			}
			return exists, nil
		})
	}
	return &Store{
		pool:           pool,
		gateway:        gateway,
		containerStore: containerStore,
		photos:         photoStore,
	}
}

type surveyPayload struct {
	ContainerID   int64  `json:"container_id"`
	ReturnEventID int64  `json:"return_event_id"`
	Verdict       string `json:"verdict"`
	DamageType    string `json:"damage_type"`
	CedexCode     string `json:"cedex_code"`
	Description   string `json:"description"`
	AuthorID      int64  `json:"author_id"`
	PhotoSHA256   string `json:"photo_sha256"`
}

// CreateSurvey сохраняет осмотр, фото, событие SURVEY_COMPLETED и проекцию в
// одной транзакции под блокировкой контейнера.
func (s *Store) CreateSurvey(ctx context.Context, containerID, returnEventID int64, verdict, damageType, cedexCode, description string, authorID int64, operationID, tmpPath string) (int64, error) {
	return s.CreateSurveyWithOptions(ctx, containerID, returnEventID, verdict, damageType, cedexCode, description, authorID, operationID, tmpPath, SurveyOptions{})
}

// CreateSurveyWithOptions выполняет осмотр с дополнительными проверками
// авторизации и optimistic version внутри транзакции.
func (s *Store) CreateSurveyWithOptions(ctx context.Context, containerID, returnEventID int64, verdict, damageType, cedexCode, description string, authorID int64, operationID, tmpPath string, opts SurveyOptions) (int64, error) {
	if s == nil || s.pool == nil || s.gateway == nil || s.containerStore == nil || s.photos == nil {
		return 0, fmt.Errorf("%w: inspection store is not initialized", ErrInvalid)
	}
	if strings.TrimSpace(tmpPath) == "" {
		return 0, fmt.Errorf("%w: staged photo path is required", ErrInvalid)
	}
	finalized := false
	finalizedPath := ""
	callbackSucceeded := false
	defer func() {
		if !finalized {
			_ = s.photos.DiscardTemp(tmpPath)
			return
		}
		// A callback error rolls the command back deterministically, so the
		// finalized file is certainly unreferenced and can be removed now. If
		// the callback succeeded but commit itself failed, the commit outcome
		// may be ambiguous; keep that orphan for grace-period cleanup.
		if !callbackSucceeded && finalizedPath != "" {
			_ = s.photos.DiscardStored(finalizedPath)
		}
	}()

	verdict = strings.ToLower(strings.TrimSpace(verdict))
	damageType = strings.TrimSpace(damageType)
	cedexCode = strings.TrimSpace(cedexCode)
	description = strings.TrimSpace(description)
	operationID = strings.TrimSpace(operationID)
	if containerID <= 0 || returnEventID <= 0 || authorID <= 0 {
		return 0, fmt.Errorf("%w: container, return event and author are required", ErrInvalid)
	}
	switch verdict {
	case "wear", "damage", "bad_repair":
	default:
		return 0, fmt.Errorf("%w: invalid survey verdict %q", ErrInvalid, verdict)
	}
	if len(damageType) > 256 || len(cedexCode) > 256 || len(description) > 4000 {
		return 0, fmt.Errorf("%w: survey text field is too long", ErrInvalid)
	}
	if operationID == "" || len(operationID) > 200 {
		return 0, fmt.Errorf("%w: operation_id is required and bounded", ErrInvalid)
	}
	for i := 0; i < len(operationID); i++ {
		c := operationID[i]
		if c <= ' ' || c == 0x7f {
			return 0, fmt.Errorf("%w: operation_id contains invalid characters", ErrInvalid)
		}
	}

	photoMime, photoSize, photoSHA, err := s.photos.InspectTemp(tmpPath)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	canonical, err := json.Marshal(surveyPayload{
		ContainerID:   containerID,
		ReturnEventID: returnEventID,
		Verdict:       verdict,
		DamageType:    damageType,
		CedexCode:     cedexCode,
		Description:   description,
		AuthorID:      authorID,
		PhotoSHA256:   photoSHA,
	})
	if err != nil {
		return 0, fmt.Errorf("encode survey payload hash: %w", err)
	}
	sum := sha256.Sum256(canonical)
	payloadHash := hex.EncodeToString(sum[:])

	var resultSurveyID int64
	err = s.gateway.WithCommand(ctx, containerID, containers.Actor{ID: authorID, Role: "terminal_worker"}, func(tx *containers.Tx, locked containers.Container) error {
		if opts.BeforeWrite != nil {
			if err := opts.BeforeWrite(ctx, tx, locked); err != nil {
				return err
			}
		}

		// Operation replay/conflict is decided before version and projection checks.
		var existingSurveyID, existingContainerID int64
		var existingHash string
		err := tx.QueryRow(ctx, `
			SELECT p.survey_id, p.payload_hash, s.container_id
			FROM photos p
			JOIN surveys s ON s.id = p.survey_id
			WHERE p.operation_id = $1`, operationID).
			Scan(&existingSurveyID, &existingHash, &existingContainerID)
		if err == nil {
			if existingHash != payloadHash || existingContainerID != containerID {
				return ErrOperationConflict
			}
			resultSurveyID = existingSurveyID
			callbackSucceeded = true
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lookup survey operation: %w", err)
		}

		if opts.CheckFresh != nil {
			if err := opts.CheckFresh(ctx, tx, locked); err != nil {
				return err
			}
		}

		var techCondition string
		var techEventID *int64
		err = tx.QueryRow(ctx, `
			SELECT tech_condition, tech_event_id
			FROM container_state
			WHERE container_id = $1`, containerID).
			Scan(&techCondition, &techEventID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: no projection", ErrSurveyConflict)
		}
		if err != nil {
			return fmt.Errorf("load projection for survey: %w", err)
		}
		if techCondition != "awaiting_survey" || techEventID == nil || *techEventID != returnEventID {
			return fmt.Errorf("%w: projection is %s with event %v, want awaiting_survey event %d", ErrSurveyConflict, techCondition, techEventID, returnEventID)
		}

		var eventContainerID int64
		var eventType string
		err = tx.QueryRow(ctx, `SELECT container_id, event_type FROM container_events WHERE id = $1`, returnEventID).
			Scan(&eventContainerID, &eventType)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: return event %d not found", ErrSurveyConflict, returnEventID)
		}
		if err != nil {
			return fmt.Errorf("load return event: %w", err)
		}
		if eventContainerID != containerID || eventType != string(domain.EventLeaseReturned) {
			return fmt.Errorf("%w: event %d is %s of container %d, want confirmed LEASE_RETURNED of container %d", ErrSurveyConflict, returnEventID, eventType, eventContainerID, containerID)
		}

		storedPath, err := s.photos.Finalize(tmpPath)
		if err != nil {
			return fmt.Errorf("finalize survey photo: %w", err)
		}
		finalized = true
		finalizedPath = storedPath

		var newSurveyID int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO surveys (container_id, return_event_id, verdict, damage_type, cedex_code, description, author_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING id`,
			containerID, returnEventID, verdict, damageType, cedexCode, description, authorID,
		).Scan(&newSurveyID); err != nil {
			return fmt.Errorf("insert survey: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO photos (survey_id, stored_path, mime, size_bytes, operation_id, payload_hash)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			newSurveyID, storedPath, photoMime, photoSize, operationID, payloadHash,
		); err != nil {
			return mapPhotoInsertError(err)
		}

		eventPayload, err := json.Marshal(domain.SurveyCompletedPayload{
			SurveyID: newSurveyID,
			Verdict:  verdict,
		})
		if err != nil {
			return fmt.Errorf("marshal SURVEY_COMPLETED payload: %w", err)
		}
		if _, _, err := s.containerStore.AppendCurrentEvent(
			ctx, tx, containerID, authorID,
			"form",
			"survey:"+operationID,
			"form-survey-"+operationID,
			domain.Event{
				Type:     domain.EventSurveyCompleted,
				Planned:  domain.Actual,
				FactDate: time.Now().UTC(),
				DateOnly: false,
				Reason:   description,
				Payload:  eventPayload,
			},
		); err != nil {
			return err
		}

		resultSurveyID = newSurveyID
		callbackSucceeded = true
		return nil
	})
	if err != nil {
		return 0, err
	}
	return resultSurveyID, nil
}

func mapPhotoInsertError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return fmt.Errorf("%w: %s", ErrOperationConflict, pgErr.ConstraintName)
	}
	return fmt.Errorf("insert survey photo: %w", err)
}

// GetSurvey возвращает осмотр и его единственное фото.
func (s *Store) GetSurvey(ctx context.Context, surveyID int64) (Survey, error) {
	if s == nil || s.pool == nil {
		return Survey{}, fmt.Errorf("%w: inspection store is not initialized", ErrInvalid)
	}
	if surveyID <= 0 {
		return Survey{}, fmt.Errorf("%w: survey id must be positive", ErrInvalid)
	}
	var v Survey
	err := s.pool.QueryRow(ctx, `
		SELECT s.id, s.container_id, s.return_event_id, s.verdict,
		       s.damage_type, s.cedex_code, s.description, s.author_id, s.created_at,
		       p.id, p.stored_path, p.mime, p.size_bytes, p.operation_id, p.payload_hash
		FROM surveys s
		JOIN photos p ON p.survey_id = s.id
		WHERE s.id = $1`, surveyID).Scan(
		&v.ID, &v.ContainerID, &v.ReturnEventID, &v.Verdict,
		&v.DamageType, &v.CedexCode, &v.Description, &v.AuthorID, &v.CreatedAt,
		&v.PhotoID, &v.StoredPath, &v.Mime, &v.SizeBytes, &v.OperationID, &v.PayloadHash,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Survey{}, fmt.Errorf("%w: survey %d", ErrNotFound, surveyID)
	}
	if err != nil {
		return Survey{}, fmt.Errorf("get survey %d: %w", surveyID, err)
	}
	return v, nil
}

// DeleteOrphans удаляет только устаревшие файлы без ссылки в БД.
func (s *Store) DeleteOrphans(grace time.Duration) (int, error) {
	if s == nil || s.photos == nil {
		return 0, fmt.Errorf("%w: inspection store is not initialized", ErrInvalid)
	}
	return s.photos.DeleteOrphans(grace)
}
