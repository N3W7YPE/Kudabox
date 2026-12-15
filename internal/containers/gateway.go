package containers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Actor описывает автора команды для контекста транзакции.
type Actor struct {
	ID   int64
	Role string
}

// Container описывает заблокированную строку реестра контейнеров.
type Container struct {
	ID              int64
	ContainerNumber string
	SizeTypeCode    string
	OwnerCode       *string
}

// Стабильные ошибки командного шлюза для различения ветвлений вызывающим кодом.
var (
	ErrNotFound      = errors.New("containers: not found")
	ErrDuplicate     = errors.New("containers: duplicate event")
	ErrConflict      = errors.New("containers: event conflict")
	ErrReviewDecided = errors.New("containers: review already decided")
	ErrInvalid       = errors.New("containers: invalid input")
)

// ConflictError описывает спорное событие, сохранённое в event_reviews.
// ReviewStatus содержит текущий статус найденной записи: "pending" для
// нового или уже ожидающего ревью либо "accepted"/"rejected" для повторного
// кандидата с той же идентичностью после принятого решения. В последнем
// случае новая запись не создаётся, а ошибка ссылается на существующее решение.
type ConflictError struct {
	ReviewID        int64
	ExistingEventID int64
	Reason          string
	ReviewStatus    string
}

// Error возвращает описание конфликта.
func (e ConflictError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("%v: review %d", ErrConflict, e.ReviewID)
	}
	return fmt.Sprintf("%v: %s (review %d)", ErrConflict, e.Reason, e.ReviewID)
}

// Unwrap связывает ConflictError с ErrConflict.
func (e ConflictError) Unwrap() error {
	return ErrConflict
}

// Gateway выполняет одну бизнес-команду в одной транзакции PostgreSQL под
// блокировкой строки containers.
type Gateway struct {
	pool  *pgxpool.Pool
	store *Store
}

// NewGateway создает шлюз команд; nil store заменяется новым Store.
func NewGateway(pool *pgxpool.Pool, store *Store) *Gateway {
	if store == nil {
		store = NewStore(pool)
	}
	return &Gateway{pool: pool, store: store}
}

// Tx оборачивает pgx.Tx и отслеживает признак единственного допустимого
// коммита при конфликте события (только pending-запись event_reviews без
// других изменений). Мутации до обнаружения конфликта (например,
// CreateRepairJob) откатываются к savepoint команды перед записью review,
// поэтому от вызывающего кода не требуется отдельно удалять их.
type Tx struct {
	tx                     pgx.Tx
	containerID            int64
	actor                  Actor
	newRepairJobID         int64
	conflictReviewInserted bool
	otherMutation          bool
	postConflictCall       bool
}

// CreateRepairJob создаёт активную заявку для заблокированного контейнера
// от имени актора команды. T12 вызывает метод после авторизации внутри
// Gateway.WithCommand, передаёт ID в AppendEvent(REPAIR_DISPATCHED) и
// возвращает ошибку AppendEvent из callback: при конфликте события заявка
// откатывается к savepoint команды, а pending-запись review коммитится.
// Вставка напрямую через SQL не даёт разрешения на исключение из проверки.
func (t *Tx) CreateRepairJob(ctx context.Context, contractorFacilityID int64, dispatchedAt time.Time) (int64, error) {
	if err := t.ensureReady(); err != nil {
		return 0, err
	}
	if t.conflictReviewInserted {
		t.postConflictCall = true
		return 0, fmt.Errorf("%w: repair job after conflict review", ErrInvalid)
	}
	if t.containerID <= 0 || t.actor.ID <= 0 || contractorFacilityID <= 0 || dispatchedAt.IsZero() {
		return 0, fmt.Errorf("%w: repair job requires a locked container, actor, contractor and dispatch time", ErrInvalid)
	}
	if t.newRepairJobID != 0 {
		return 0, fmt.Errorf("%w: repair job already created by this command", ErrInvalid)
	}
	var id int64
	err := t.tx.QueryRow(ctx, `
INSERT INTO repair_jobs (container_id, contractor_facility_id, dispatched_by, dispatched_at)
VALUES ($1, $2, $3, $4) RETURNING id`, t.containerID, contractorFacilityID, t.actor.ID, dispatchedAt).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("create repair job: %w", err)
	}
	t.newRepairJobID = id
	t.otherMutation = true
	return id, nil
}

func (t *Tx) validateNewRepairJob(ctx context.Context, containerID, jobID, contractorFacilityID int64) error {
	if jobID <= 0 || jobID != t.newRepairJobID || containerID != t.containerID {
		return fmt.Errorf("%w: repair job %d was not created by this command for container %d", ErrInvalid, jobID, containerID)
	}
	var active bool
	if err := t.tx.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM repair_jobs
    WHERE id = $1 AND container_id = $2 AND contractor_facility_id = $3 AND completed_at IS NULL
)`, jobID, containerID, contractorFacilityID).Scan(&active); err != nil {
		return fmt.Errorf("check new repair job: %w", err)
	}
	if !active {
		return fmt.Errorf("%w: repair job %d is missing, inactive or belongs to a different contractor", ErrInvalid, jobID)
	}
	return nil
}

// Exec выполняет SQL в транзакции и учитывает изменяющие вызовы.
func (t *Tx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := t.ensureReady(); err != nil {
		return pgconn.CommandTag{}, err
	}
	if t.conflictReviewInserted {
		t.postConflictCall = true
	}
	tag, err := t.tx.Exec(ctx, sql, args...)
	if err == nil && isMutatingSQL(sql) {
		t.otherMutation = true
	}
	return tag, err
}

// Query выполняет запрос в транзакции.
func (t *Tx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := t.ensureReady(); err != nil {
		return nil, err
	}
	if t.conflictReviewInserted {
		t.postConflictCall = true
	}
	if isMutatingSQL(sql) {
		t.otherMutation = true
	}
	return t.tx.Query(ctx, sql, args...)
}

// QueryRow выполняет запрос одной строки в транзакции.
func (t *Tx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := t.ensureReady(); err != nil {
		return errRow{err: err}
	}
	if t.conflictReviewInserted {
		t.postConflictCall = true
	}
	if isMutatingSQL(sql) {
		t.otherMutation = true
	}
	return t.tx.QueryRow(ctx, sql, args...)
}

type errRow struct {
	err error
}

func (r errRow) Scan(...any) error {
	return r.err
}

func (t *Tx) ensureReady() error {
	if t == nil || t.tx == nil {
		return fmt.Errorf("%w: transaction is nil", ErrInvalid)
	}
	return nil
}

// rollbackCommandMutations откатывает все изменения, сделанные в текущей
// команде до обнаружения конфликта события, оставляя блокировку containers и
// возможность записать только pending-запись event_reviews.
func (t *Tx) rollbackCommandMutations(ctx context.Context) error {
	if err := t.ensureReady(); err != nil {
		return err
	}
	if !t.otherMutation && t.newRepairJobID == 0 {
		return nil
	}
	if _, err := t.tx.Exec(ctx, `ROLLBACK TO SAVEPOINT kudabox_command`); err != nil {
		return fmt.Errorf("rollback command mutations: %w", err)
	}
	t.otherMutation = false
	t.newRepairJobID = 0
	return nil
}

func (t *Tx) canCommitConflictReview() bool {
	return t.conflictReviewInserted && !t.otherMutation && !t.postConflictCall
}

func isMutatingSQL(sql string) bool {
	s := strings.TrimSpace(sql)
	for strings.HasPrefix(s, "--") {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			return false
		}
		s = strings.TrimSpace(s[i+1:])
	}
	upper := strings.ToUpper(s)
	for _, prefix := range []string{"SELECT", "SHOW", "EXPLAIN", "VALUES", "TABLE"} {
		if strings.HasPrefix(upper, prefix) {
			return false
		}
	}
	return true
}

const selectContainerForUpdateSQL = `
SELECT id, container_number, size_type_code, owner_code
FROM containers
WHERE id = $1
FOR UPDATE`

// WithCommand выполняет fn в одной транзакции под блокировкой строки
// containers. При ошибке транзакция откатывается, кроме пути
// AppendEvent->ErrConflict: мутации callback до обнаружения конфликта
// откатываются к savepoint команды, а вставленная pending-запись event_reviews
// коммитится, если callback немедленно вернул ErrConflict без вызовов после
// конфликта.
func (g *Gateway) WithCommand(ctx context.Context, containerID int64, actor Actor, fn func(tx *Tx, locked Container) error) error {
	if g == nil || g.pool == nil || g.store == nil {
		return fmt.Errorf("%w: gateway is not initialized", ErrInvalid)
	}
	if fn == nil {
		return fmt.Errorf("%w: command callback is required", ErrInvalid)
	}
	pgxTx, err := g.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin container command: %w", err)
	}
	finished := false
	rollback := func() {
		_ = pgxTx.Rollback(context.Background())
		finished = true
	}
	defer func() {
		if !finished {
			_ = pgxTx.Rollback(context.Background())
		}
	}()

	tx := &Tx{tx: pgxTx, containerID: containerID, actor: actor}
	var locked Container
	var ownerCode *string
	err = pgxTx.QueryRow(ctx, selectContainerForUpdateSQL, containerID).Scan(
		&locked.ID, &locked.ContainerNumber, &locked.SizeTypeCode, &ownerCode,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		rollback()
		return fmt.Errorf("%w: container %d", ErrNotFound, containerID)
	}
	if err != nil {
		rollback()
		return fmt.Errorf("lock container %d: %w", containerID, err)
	}
	locked.OwnerCode = ownerCode

	if _, err := pgxTx.Exec(ctx, `SAVEPOINT kudabox_command`); err != nil {
		rollback()
		return fmt.Errorf("create command savepoint for container %d: %w", containerID, err)
	}

	fnErr := fn(tx, locked)
	if fnErr == nil {
		if tx.conflictReviewInserted {
			rollback()
			return fmt.Errorf("%w: callback must return conflict", ErrConflict)
		}
		if err := pgxTx.Commit(ctx); err != nil {
			rollback()
			return fmt.Errorf("commit container command %d: %w", containerID, err)
		}
		finished = true
		return nil
	}
	if errors.Is(fnErr, ErrConflict) && tx.canCommitConflictReview() {
		if err := pgxTx.Commit(ctx); err != nil {
			rollback()
			return fmt.Errorf("commit conflict review for container %d: %w", containerID, err)
		}
		finished = true
		return fnErr
	}
	rollback()
	if errors.Is(fnErr, ErrConflict) && tx.conflictReviewInserted {
		return fmt.Errorf("%w: conflict review was rolled back after other command changes", ErrInvalid)
	}
	return fnErr
}
