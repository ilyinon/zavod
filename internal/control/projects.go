package control

import (
	"context"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"reviewloop/internal/contract"
	"reviewloop/internal/workspace"
)

func (s *Service) CreateProject(ctx context.Context, p contract.Project) (contract.ProjectSummary, error) {
	p.Name = strings.TrimSpace(p.Name)
	if !contract.ValidID(p.ID) || p.Name == "" || utf8.RuneCountInString(p.Name) > 100 {
		return contract.ProjectSummary{}, contract.Fail("invalid_input", "Укажи ID и название проекта до 100 символов.")
	}
	if err := validateProject(ctx, &p); err != nil {
		return contract.ProjectSummary{}, contract.Fail("invalid_input", err.Error())
	}
	return p.Summary(), s.Store.SaveProject(ctx, p)
}

func validateProject(ctx context.Context, p *contract.Project) error {
	if p.Mode == "workspace" {
		w := p.Workspace
		if w == nil || p.Profile != nil || p.Repo != "" || p.Base != "" || w.Parallelism < 1 || w.Parallelism > 32 {
			return contract.Fail("invalid_input", "Проверь манифест Workspace и parallelism.")
		}
		w.OperationID, w.Key, w.Task, w.SavedModelID, w.Publish = "", "", "", "", false
		if err := validateWorkspaceChecks(*w); err != nil {
			return err
		}
		if w.Sources != nil {
			if err := w.Sources.Validate(); err != nil {
				return err
			}
		}
		// Validate even components that only match a future task.
		if _, err := selectComponents(w.Components, "", true); err != nil {
			return err
		}
		for _, c := range w.Components {
			if _, _, err := workspace.Resolve(ctx, c.Repo, c.Base); err != nil {
				return err
			}
			profile, err := componentProfile(c, *w, nil)
			if err != nil {
				return err
			}
			if err = profile.Validate(false); err != nil {
				return err
			}
		}
		return nil
	}
	if p.Workspace != nil || (p.Mode != "local" && p.Mode != "project") || !filepath.IsAbs(p.Repo) || strings.TrimSpace(p.Base) == "" {
		return contract.Fail("invalid_input", "Укажи тип проекта, абсолютный путь к репозиторию и базовую ветку.")
	}
	if p.Mode == "project" && (p.Profile == nil || p.Profile.Sources == nil || p.Profile.GitHub != nil) {
		return contract.Fail("invalid_input", "Для Project нужен профиль с Jira.")
	}
	if p.Profile != nil {
		if err := p.Profile.Validate(false); err != nil {
			return err
		}
	}
	root, _, err := workspace.Resolve(ctx, p.Repo, p.Base)
	if err != nil {
		return err
	}
	p.Repo = root
	return nil
}

func (s *Service) CreateTask(ctx context.Context, id string, t contract.TaskInput) (contract.TaskInput, error) {
	p, err := s.Store.Project(ctx, id)
	if err != nil {
		return contract.TaskInput{}, err
	}
	t.Key = strings.TrimSpace(t.Key)
	if !contract.ValidID(t.ID) || t.Key == "" || utf8.RuneCountInString(t.Key) > 80 || strings.ContainsRune(t.Key, 0) || len(t.Text) > 1<<20 {
		return contract.TaskInput{}, contract.Fail("invalid_input", "Проверь ключ и размер текста задачи.")
	}
	summary := p.Summary()
	if summary.Jira {
		if t.Text != "" || t.Issue != 0 {
			return contract.TaskInput{}, contract.Fail("invalid_input", "Для Jira нужен только ключ задачи.")
		}
	} else if t.Issue != 0 {
		if t.Issue < 1 || summary.Forge != "GitHub" || t.Text != "" {
			return contract.TaskInput{}, contract.Fail("invalid_input", "Проверь номер Issue и профиль GitHub.")
		}
	} else if strings.TrimSpace(t.Text) == "" {
		return contract.TaskInput{}, contract.Fail("invalid_input", "Добавь описание задачи.")
	}
	return t, s.Store.SaveTask(ctx, id, t)
}

func (s *Service) StartTask(ctx context.Context, projectID, taskID string, opts contract.StartTask) (contract.Receipt, error) {
	t, op, err := s.Store.Task(ctx, projectID, taskID)
	if err != nil {
		return contract.Receipt{}, err
	}
	p, err := s.Store.Project(ctx, projectID)
	if err != nil {
		return contract.Receipt{}, err
	}
	if w := p.Workspace; w != nil {
		if opts.Bugfix || opts.ReviewMode != "" {
			return contract.Receipt{}, contract.Fail("invalid_input", "Workspace использует проверки компонентов.")
		}
		w.Key, w.Task, w.OperationID = t.Key, t.Text, op
		w.SavedModelID, w.Publish = opts.SavedModelID, opts.Publish
		return s.CreateWorkspace(ctx, *w)
	}
	in := contract.CreateRun{OperationID: op, Repo: p.Repo, Base: p.Base, Key: t.Key, Task: t.Text, TaskSource: "dashboard", ImportJira: p.Mode == "project", Issue: t.Issue, SavedModelID: opts.SavedModelID, ReviewMode: opts.ReviewMode, Bugfix: opts.Bugfix, Publish: opts.Publish}
	if p.Profile != nil {
		in.Profile = *p.Profile
	} else if opts.SavedModelID == "" {
		return contract.Receipt{}, contract.Fail("invalid_input", "Подключи модель перед запуском.")
	}
	return s.Create(ctx, in)
}
