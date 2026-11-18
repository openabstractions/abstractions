package setup

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

// DefaultBF16Controller binds the reviewed model plan to the application's
// private intent/staging paths, the public OA transfer, and the fixed installed
// selection provider configuration bridge. A nil selected reports engine preparation.
// An optional observer re-reads the exact public program-scoped image policy;
// it is never taken from a browser request. Routing and live health have their
// own readers.
func DefaultBF16Controller(ctx context.Context, selected func(context.Context) (bool, error)) (ModelController, error) {
	journal, err := DefaultJournal()
	if err != nil {
		return ModelController{}, err
	}
	// Downloads go into the provider's own download folder, on its models
	// folder's volume, and the provider publishes each by rename: the disk
	// holds one file per download (VISION 2026-10-01).
	root, downloads, err := defaultSelectionProviderFolders(ctx)
	if err != nil {
		return ModelController{}, err
	}
	return ModelController{
		JournalPath:  filepath.Join(filepath.Dir(journal.Path), "model.json"),
		StageDir:     downloads,
		ProviderRoot: root,
		Transfer:     PublicTransfer{},
		Stage: func(ctx context.Context, root string, files BF16StageFiles, progress func(int64, int64) error, replace bool) error {
			return ConfigureSelectionProvider(ctx, root, files.Main, files.Encoder, files.VAE, files.BackendArchive, progress, replace)
		},
		Probe:    ProbeSelectionProvider,
		Selected: selected,
	}, nil
}

// DefaultStepBF16Controller gives Setup's starter step the provider's
// staged-model observation. The deep check still belongs to Configure.
func DefaultStepBF16Controller(ctx context.Context) (ModelController, error) {
	return DefaultBF16Controller(ctx, func(ctx context.Context) (bool, error) {
		return stagedPictureModel(ctx, BF16ModelID)
	})
}

func stagedPictureModel(ctx context.Context, model string) (bool, error) {
	staged, err := SelectionProviderStagedModels(ctx)
	return slices.Contains(staged, model), err
}

// OpenPictureChoiceController binds the resolved offer to its existing
// controller. Only the shared engine needs the Setup plan journal.
func OpenPictureChoiceController(ctx context.Context, engine AppID, plan ModelPlan, journal func() (Journal, error)) (ModelController, error) {
	if _, staged := stagedEngineRuntime(engine); staged && SeparatePictureOffers(engine) {
		j, err := journal()
		if err != nil {
			return ModelController{}, err
		}
		return StagedPictureController(j, engine, plan)
	}
	return DefaultChoiceController(ctx, plan)
}

// DefaultChoiceController binds one offered picture model plan
// (PictureModelChoices) to its own journal beside the starter plan's, the
// same staging folder and transfer, and the installed provider's model verb.
// Its probe requires the provider to verify and to serve the plan's model.
func DefaultChoiceController(ctx context.Context, plan ModelPlan) (ModelController, error) {
	known := slices.IndexFunc(PictureModelChoices(), func(p ModelPlan) bool { return p.ID == plan.ID })
	if known < 0 {
		return ModelController{}, errors.New("unknown picture model plan")
	}
	starter, err := DefaultBF16Controller(ctx, func(context.Context) (bool, error) { return false, nil })
	if err != nil {
		return ModelController{}, err
	}
	model := plan.Model
	return ModelController{
		Plan:         &plan,
		JournalPath:  filepath.Join(filepath.Dir(starter.JournalPath), "model-"+strings.TrimPrefix(model, "user.")+".json"),
		StageDir:     starter.StageDir,
		ProviderRoot: starter.ProviderRoot,
		Transfer:     PublicTransfer{},
		StagedModels: SelectionProviderStagedModels,
		StageModel:   StageSelectionProviderModel,
		Probe: func(ctx context.Context, root string) (bool, error) {
			verified, err := ProbeSelectionProvider(ctx, root)
			if err != nil || !verified {
				return false, err
			}
			return stagedPictureModel(ctx, model)
		},
	}, nil
}
