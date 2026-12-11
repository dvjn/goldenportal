package connection

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// gitlabProtection is the field environments carry their protection in,
// read only when a source names it, as it takes requests, and a paid tier
// and a role many tokens lack.
const gitlabProtection = "_protection"

// gitlabProtectionNeeds is what reading protected environments takes.
const gitlabProtectionNeeds = "GitLab Premium or Ultimate, and at least the Maintainer role there"

// gitlabProtections are the protected environments that apply to one
// project's environments: its own, by environment name, and those of each
// group above it, by deployment tier, top-level group first. A nil map is
// one GitLab refused, so it says nothing either way.
type gitlabProtections struct {
	project map[string]any
	groups  []map[string]any
	// refused is whether GitLab refused the project's own, which takes a
	// paid tier and the Maintainer role.
	refused bool
}

// of is the protection of an environment: every protected environment
// object that applies to it, the project's own and then each group's, as
// GitLab enforces them all; or nil when GitLab refused one of the lists,
// since what it holds might apply.
func (p *gitlabProtections) of(environment map[string]any) any {
	if p.project == nil {
		return nil
	}
	name, _ := environment["name"].(string)
	tier, _ := environment["tier"].(string)
	all := []any{}
	if own := p.project[name]; own != nil {
		all = append(all, own)
	}
	for _, group := range p.groups {
		if group == nil {
			return nil
		}
		if protection := group[tier]; protection != nil {
			all = append(all, protection)
		}
	}

	return all
}

// gitlabProtectionGroups reads each group's protected environments once,
// as every project beneath it shares them.
type gitlabProtectionGroups struct {
	mu   sync.Mutex
	read map[string]*gitlabProtectionGroup
	// refused are the groups whose own GitLab refused.
	refused []string
}

// gitlabProtectionGroup is one group's read, which projects beneath it
// wait for once it's begun, rather than read again.
type gitlabProtectionGroup struct {
	done        chan struct{}
	protections map[string]any
	err         error
}

func newGitLabProtectionGroups() *gitlabProtectionGroups {
	return &gitlabProtectionGroups{read: map[string]*gitlabProtectionGroup{}}
}

// protections reads the protected environments that apply to the project
// at base: one list of its own and one of each group above it, however many
// environments it has.
func (g *gitlabProtectionGroups) protections(ctx context.Context, client *gitlabClient, base string, project map[string]any) (*gitlabProtections, error) {
	own, err := gitlabProtectionList(ctx, client, base+"protected_environments")
	switch {
	case apiStatus(err) == http.StatusForbidden:
		return &gitlabProtections{refused: true}, nil
	case apiGone(err):
		// An instance without the paid tiers' API has no such list, while
		// the project is there.
		switch again := gitlabUnlessGone(ctx, client, base, err); {
		case again == nil:
			return &gitlabProtections{}, nil
		case again != err:
			return nil, again
		}
		return &gitlabProtections{refused: true}, nil
	case err != nil:
		return nil, err
	}
	protections := &gitlabProtections{project: own}
	ns, _ := project["namespace"].(map[string]any)
	if ns["kind"] == "user" {
		return protections, nil
	}
	namespace, _ := ns["full_path"].(string)
	parts := strings.Split(namespace, "/")
	for i := range parts {
		if namespace == "" {
			break
		}
		group, err := g.group(ctx, client, strings.Join(parts[:i+1], "/"))
		if err != nil {
			return nil, err
		}
		protections.groups = append(protections.groups, group)
	}

	return protections, nil
}

// group is a group's protected environments by deployment tier, or nil
// when GitLab refuses them, as it does below the role that manages them,
// or doesn't show the group. Only the read's first asker reads it, without
// holding up asks about other groups; one that fails isn't kept, so the
// next project beneath the group asks again.
func (g *gitlabProtectionGroups) group(ctx context.Context, client *gitlabClient, path string) (map[string]any, error) {
	g.mu.Lock()
	read, began := g.read[path]
	if !began {
		read = &gitlabProtectionGroup{done: make(chan struct{})}
		g.read[path] = read
	}
	g.mu.Unlock()
	if began {
		select {
		case <-read.done:
			return read.protections, read.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	protections, err := gitlabProtectionList(ctx, client, "groups/"+url.PathEscape(path)+"/protected_environments")
	refused := apiStatus(err) == http.StatusForbidden || apiGone(err)
	if refused {
		protections, err = nil, nil
	}
	g.mu.Lock()
	if refused {
		g.refused = append(g.refused, path)
	}
	if err != nil {
		delete(g.read, path)
	}
	g.mu.Unlock()
	read.protections, read.err = protections, err
	close(read.done)

	return protections, err
}

// gitlabProtectionList reads a list of protected environments by name.
func gitlabProtectionList(ctx context.Context, client *gitlabClient, path string) (map[string]any, error) {
	byName := map[string]any{}
	err := client.list(ctx, path, func(page []map[string]any) (bool, error) {
		for _, protection := range page {
			if name, _ := protection["name"].(string); name != "" {
				byName[name] = protection
			}
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}

	return byName, nil
}
