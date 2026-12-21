import { ReactNode } from 'react';
import { Navigate, useLocation } from 'react-router-dom';
import { useAuth, hasRole, type UserRole } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useNamespaceRole, useNamespaces } from '@/contexts/NamespaceContext';

type ProtectedRouteProps = {
  children: ReactNode;
  requiredRole?: UserRole;
  /**
   * Whether requiredRole is checked against the role in the selected
   * namespace while namespaces are on, for a page that works on one namespace.
   */
  namespaceScoped?: boolean;
};

export function ProtectedRoute({
  children,
  requiredRole,
  namespaceScoped = false,
}: ProtectedRouteProps) {
  const config = useConfig();
  const { isAuthenticated, isLoading, setupRequired, user } = useAuth();
  const namespaces = useNamespaces();
  const namespaceRole = useNamespaceRole();
  const location = useLocation();
  const byNamespace = namespaceScoped && namespaceRole !== undefined;

  if (config.authMode !== 'builtin') {
    return <>{children}</>;
  }

  if (isLoading) {
    return null;
  }

  if (setupRequired && !isAuthenticated) {
    return <Navigate to="/setup" state={{ from: location }} replace />;
  }

  if (!isAuthenticated) {
    return <Navigate to="/login" state={{ from: location }} replace />;
  }

  if (byNamespace && !namespaces.loaded) {
    return null;
  }

  const role = byNamespace ? namespaceRole : user?.role;
  if (requiredRole && user && !(role && hasRole(role, requiredRole))) {
    return <Navigate to="/" replace />;
  }

  return <>{children}</>;
}
