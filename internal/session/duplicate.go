package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/dseif0x/agents-operator/internal/reconcile"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/dseif0x/agents-operator/internal/config"
	"github.com/dseif0x/agents-operator/internal/store"
)

// DuplicateRequest is the JSON body of POST /sessions/{id}/duplicate.
type DuplicateRequest struct {
	// Name of the new session; empty picks the source's name with the
	// next free number ("reviewer 2").
	Name string `json:"name"`
	// Memories copies the source's memories into the new session.
	Memories bool `json:"memories"`
}

// Duplicate creates a new session with the settings of one of the owner's
// sessions: the agent, repositories, image, volume size and storage class,
// resources and scheduling, Kubernetes and local network access,
// environment, persona and agent definition, AI account, MCP servers,
// skills, autonomy, git credentials and the git accounts picked,
// notifications, context compression and interface. It gets a handle,
// volume, conversation and runner token of its own, and starts like any new
// session. The copy is made here, from the stored row, so nothing of it
// (environment values included) passes through the client. Account, MCP
// server and skill references the owner has deleted since are dropped, as a
// start of the source ignores them (a session that picks its git accounts
// keeps picking, with those that are left). The copy joins the source's
// family (store.Session.OriginID) and its project.
//
// Not copied: the workspace and the conversation (the new session clones
// its repositories into an empty volume), the model picked in the
// conversation header (it lives in the runner's state on the volume),
// routines, chat memberships, a sandbox cluster, and the memories unless
// asked for.
func (s *Service) Duplicate(ctx context.Context, owner *store.User, id string, req DuplicateRequest) (*store.Session, error) {
	src, err := s.Get(ctx, owner.ID, id)
	if err != nil {
		return nil, err
	}
	if src.State == store.StateDeleting {
		return nil, ErrInvalidTransition
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		if name, err = s.copyName(ctx, owner.ID, src.Name); err != nil {
			return nil, err
		}
	}
	cr, err := s.requestFrom(ctx, owner.ID, src)
	if err != nil {
		return nil, err
	}
	cr.Name = name
	// Copies of copies join the family of the first one.
	cr.origin = cmp.Or(src.OriginID, src.ID)
	sess, err := s.Create(ctx, owner, cr)
	if err != nil {
		return nil, err
	}
	s.event(ctx, sess.ID, "user", "settings copied from "+src.Name)
	if req.Memories {
		if err := s.copyMemories(ctx, src.ID, sess.ID); err != nil {
			s.Log.Warn("copying memories", "from", src.ID, "to", sess.ID, "err", err)
		}
	}
	return sess, nil
}

// requestFrom turns a stored session into the create request that makes
// another one like it.
func (s *Service) requestFrom(ctx context.Context, ownerID string, src *store.Session) (CreateRequest, error) {
	aiAccount := src.AIAccount
	if err := s.checkAIAccount(ctx, ownerID, src.Agent, aiAccount, src.Offline); err != nil {
		var ve *ValidationError
		if !errors.As(err, &ve) {
			return CreateRequest{}, err
		}
		aiAccount = "" // deleted since: the owner's default, as at the source's start
	}
	mcpServers, err := s.liveAccounts(ctx, ownerID, src.MCPServers, store.AcctMCPServer)
	if err != nil {
		return CreateRequest{}, err
	}
	gitAccounts, err := s.liveAccounts(ctx, ownerID, src.GitAccounts, store.AcctGitHTTPS, store.AcctGitSSH)
	if err != nil {
		return CreateRequest{}, err
	}
	skills, err := s.liveSkills(ctx, ownerID, src.Skills)
	if err != nil {
		return CreateRequest{}, err
	}
	pvcSize, storageClass := s.volumeOf(ctx, src)
	gitCredentials, notifications, direct := !src.NoGitCredentials, !src.NoNotifications, !src.NoDirect
	iface := cmp.Or(src.Interface, store.InterfaceTerminal)
	return CreateRequest{
		Agent:              src.Agent,
		Repos:              slices.Clone(src.Repos),
		ImageTag:           src.ImageTag,
		PVCSize:            pvcSize,
		StorageClass:       storageClass,
		RuntimeClass:       src.RuntimeClass,
		Resources:          cloneResources(src.Resources),
		NodeSelector:       maps.Clone(src.NodeSelector),
		Tolerations:        slices.Clone(src.Tolerations),
		Env:                maps.Clone(src.Env),
		Autonomous:         &src.Autonomous,
		GitCredentials:     &gitCredentials,
		PickGitAccounts:    &src.PickGitAccounts,
		GitAccounts:        &gitAccounts,
		ContextCompression: &src.ContextCompression,
		Notifications:      &notifications,
		DirectMessages:     &direct,
		Interface:          &iface,
		Egress:             slices.Clone(src.Egress),
		Offline:            &src.Offline,
		Persona:            src.Persona,
		AgentDefinition:    src.AgentDefinition,
		K8sAccess:          src.K8sAccess,
		K8sNamespaces:      slices.Clone(src.K8sNamespaces),
		AIAccount:          &aiAccount,
		MCPServers:         &mcpServers,
		Skills:             &skills,
		ProjectID:          src.ProjectID,
	}, nil
}

func cloneResources(r config.Resources) config.Resources {
	r.Requests.Extended = maps.Clone(r.Requests.Extended)
	r.Limits.Extended = maps.Clone(r.Limits.Extended)
	return r
}

// liveAccounts keeps the ids that are still accounts of the owner's of one
// of the given kinds.
func (s *Service) liveAccounts(ctx context.Context, ownerID string, ids []string, kinds ...string) ([]string, error) {
	out := []string{}
	for _, id := range ids {
		a, err := s.Store.Accounts().Get(ctx, ownerID, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if slices.Contains(kinds, a.Kind) {
			out = append(out, id)
		}
	}
	return out, nil
}

// liveSkills keeps the ids that are still in the owner's skill library.
func (s *Service) liveSkills(ctx context.Context, ownerID string, ids []string) ([]string, error) {
	out := []string{}
	for _, id := range ids {
		_, err := s.Store.Skills().Get(ctx, ownerID, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// copyName picks "<name> <n>" with the lowest n from 2 that none of the
// owner's sessions is called yet. A trailing number of the source's name is
// counted on from rather than added to ("reviewer 2" → "reviewer 3").
func (s *Service) copyName(ctx context.Context, ownerID, name string) (string, error) {
	sessions, err := s.Store.Sessions().List(ctx, ownerID)
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, o := range sessions {
		taken[o.Name] = true
	}
	base, n := name, 2
	if i := strings.LastIndexByte(name, ' '); i > 0 {
		if k, err := strconv.Atoi(name[i+1:]); err == nil && k >= 1 && k < 1<<20 {
			base, n = name[:i], k+1
		}
	}
	for ; ; n++ {
		suffix := fmt.Sprintf(" %d", n)
		b := []rune(base)
		if len(b)+len(suffix) > maxNameLen {
			b = b[:maxNameLen-len(suffix)]
		}
		if c := strings.TrimRight(string(b), " ") + suffix; !taken[c] {
			return c, nil
		}
	}
}

// maxNameLen is the longest session name nameRE allows, in characters.
const maxNameLen = 63

// copyMemories copies one session's memories to another, in their order.
func (s *Service) copyMemories(ctx context.Context, fromID, toID string) error {
	ms, err := s.Store.Memories().List(ctx, fromID)
	if err != nil {
		return err
	}
	for _, m := range ms {
		if err := s.Store.Memories().Add(ctx, &store.AgentMemory{SessionID: toID, Text: m.Text, Source: m.Source}); err != nil {
			return err
		}
	}
	return nil
}

// volumeOf is the size and storage class of a session's volume as it is:
// what its claim says once it has a volume, else what the session's record
// says. A volume moved to another class since the session was created (and
// its old class retired) must not send the copy looking for the old one.
func (s *Service) volumeOf(ctx context.Context, src *store.Session) (size, class string) {
	size, class = src.PVCSize, src.StorageClass
	if s.Creds == nil || s.Creds.CS == nil {
		return size, class
	}
	pvc, err := s.Creds.CS.CoreV1().PersistentVolumeClaims(s.Creds.Namespace).Get(ctx, reconcile.ObjectName(src.ID), metav1.GetOptions{})
	if err != nil || pvc.Status.Phase != corev1.ClaimBound {
		return size, class
	}
	if sc := pvc.Spec.StorageClassName; sc != nil && *sc != "" {
		class = *sc
	}
	if q, ok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
		size = q.String()
	}
	return size, class
}
