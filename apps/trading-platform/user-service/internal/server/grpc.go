package server

import (
	"context"
	"strings"

	pkgauth "tickr/pkg/auth"
	apperrors "tickr/pkg/errors"
	userv1 "tickr/shared/gen/go/user/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// GRPCServer exposes internal user identity and token verification gRPC endpoints.
type GRPCServer struct {
	userv1.UnimplementedUserServiceServer
	store  UserStore
	tokens *pkgauth.TokenManager
}

// NewGRPCServer constructs a GRPCServer backed by store and tokens.
func NewGRPCServer(st UserStore, tokens *pkgauth.TokenManager) *GRPCServer {
	return &GRPCServer{store: st, tokens: tokens}
}

// GetProfile retrieves a user's sanitized profile and RBAC roles.
func (g *GRPCServer) GetProfile(ctx context.Context, req *userv1.GetProfileRequest) (*userv1.GetProfileResponse, error) {
	if strings.TrimSpace(req.GetUserId()) == "" {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, "user_id is required"))
	}
	rec, err := g.store.GetUserProfile(ctx, req.GetUserId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &userv1.GetProfileResponse{
		Profile: &userv1.UserProfile{
			UserId:      rec.ID,
			Email:       rec.Email,
			DisplayName: rec.DisplayName,
			Status:      rec.Status,
			Roles:       rec.Roles,
			CreatedAt:   timestamppb.New(rec.CreatedAt),
		},
	}, nil
}

// VerifyAccessToken validates a bearer JWT and re-verifies live user status and roles.
func (g *GRPCServer) VerifyAccessToken(ctx context.Context, req *userv1.VerifyAccessTokenRequest) (*userv1.VerifyAccessTokenResponse, error) {
	claims, err := g.tokens.VerifyAccessToken(req.GetAccessToken())
	if err != nil {
		return &userv1.VerifyAccessTokenResponse{Valid: false}, nil
	}
	rec, pErr := g.store.GetUserProfile(ctx, claims.UserID)
	if pErr != nil || rec.Status != "ACTIVE" {
		return &userv1.VerifyAccessTokenResponse{Valid: false}, nil
	}
	return &userv1.VerifyAccessTokenResponse{
		Valid:  true,
		UserId: rec.ID,
		Email:  rec.Email,
		Roles:  rec.Roles,
	}, nil
}
