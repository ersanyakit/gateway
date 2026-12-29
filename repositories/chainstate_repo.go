package repositories

import (
	"context"
	"core/constants"
	"core/models"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrUnsupportedChainID = errors.New("unsupported chain id")

type ChainStateRepo struct {
	db *gorm.DB
}

func NewChainStateRepo(db *gorm.DB) *ChainStateRepo {
	return &ChainStateRepo{db: db}
}

func (r *ChainStateRepo) Get(ctx context.Context, chainID constants.ChainID) (*models.ChainState, error) {
	if !constants.IsSupportedChainID(chainID) {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedChainID, chainID)
	}

	var state models.ChainState
	db := r.db.WithContext(ctx)
	err := db.First(&state, eq("chain_id", chainID)).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// Another scanner may already have published a checkpoint.
		initial := models.ChainState{ChainID: chainID}
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&initial).Error; err != nil {
			return nil, err
		}
		err = db.First(&state, eq("chain_id", chainID)).Error
	}
	if err != nil {
		return nil, err
	}
	return &state, nil
}

func (r *ChainStateRepo) Update(ctx context.Context, state *models.ChainState) error {
	if state == nil {
		return errors.New("chain state is nil")
	}
	if !constants.IsSupportedChainID(state.ChainID) {
		return fmt.Errorf("%w: %d", ErrUnsupportedChainID, state.ChainID)
	}

	state.UpdatedAt = time.Now()
	// A stale observation may advance finality, but only an explicit rollback
	// may rewind the processed height. Keep the hashes paired with that height.
	advance := clause.Or(
		eq("excluded.continuity_status", "rollback_required"),
		eq("chain_states.last_processed_block", nil),
		gte("excluded.last_processed_block", column("chain_states.last_processed_block")),
	)
	changes := clause.AssignmentColumns([]string{"continuity_status", "continuity_reason", "updated_at"})
	for _, name := range []string{"last_processed_block", "last_processed_hash", "last_processed_parent_hash"} {
		changes = append(changes, checkpointAssignment(name, advance))
	}
	changes = append(changes,
		checkpointAssignment("last_confirmed_block", clause.Or(
			eq("chain_states.last_confirmed_block", nil),
			gt("excluded.last_confirmed_block", column("chain_states.last_confirmed_block")),
		)),
		checkpointAssignment("scanner_start_block", clause.Or(eq("chain_states.scanner_start_block", nil), eq("chain_states.scanner_start_block", 0))),
		checkpointAssignment("scanner_start_policy", clause.Or(eq("chain_states.scanner_start_policy", nil), eq("chain_states.scanner_start_policy", ""))),
	)
	return r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "chain_id"}},
		DoUpdates: changes,
	}).Create(state).Error
}

func checkpointAssignment(name string, replace clause.Expression) clause.Assignment {
	return clause.Assignment{
		Column: column(name),
		Value:  chooseValue(replace, column("excluded."+name), column("chain_states."+name)),
	}
}

func (r *ChainStateRepo) Exists(ctx context.Context, chainID int64) (bool, error) {
	var count int64
	if err := r.db.WithContext(ctx).Model(&models.ChainState{}).Where(eq("chain_id", chainID)).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func (r *ChainStateRepo) ListAll(ctx context.Context) ([]models.ChainState, error) {
	var states []models.ChainState
	if err := r.db.WithContext(ctx).Find(&states).Error; err != nil {
		return nil, err
	}
	return states, nil
}

func (r *ChainStateRepo) DeleteUnsupported(ctx context.Context, supported []constants.ChainID) (int64, error) {
	if len(supported) == 0 {
		supported = constants.AllChainIDs()
	}

	ids := make([]int64, 0, len(supported))
	seen := make(map[constants.ChainID]struct{}, len(supported))
	for _, chainID := range supported {
		if !constants.IsSupportedChainID(chainID) {
			return 0, fmt.Errorf("%w: %d", ErrUnsupportedChainID, chainID)
		}
		if _, ok := seen[chainID]; ok {
			continue
		}
		seen[chainID] = struct{}{}
		ids = append(ids, int64(chainID))
	}

	result := r.db.WithContext(ctx).
		Where(clause.Not(in("chain_id", ids))).
		Delete(&models.ChainState{})
	return result.RowsAffected, result.Error
}
