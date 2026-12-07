import { ReactNode } from 'react';
import { Navigate, useLocation } from 'react-router-dom';
import { useAuth, hasRole, type UserRole } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useProjectRole, useProjects } from '@/contexts/ProjectContext';

type ProtectedRouteProps = {
  children: ReactNode;
  requiredRole?: UserRole;
  /**
   * Whether requiredRole is checked against the role in the selected
   * project while projects are on, for a page that works on one project.
   */
  projectScoped?: boolean;
};

export function ProtectedRoute({
  children,
  requiredRole,
  projectScoped = false,
}: ProtectedRouteProps) {
  const config = useConfig();
  const { isAuthenticated, isLoading, setupRequired, user } = useAuth();
  const projects = useProjects();
  const projectRole = useProjectRole();
  const location = useLocation();
  const byProject = projectScoped && projectRole !== undefined;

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

  if (byProject && !projects.loaded) {
    return null;
  }

  const role = byProject ? projectRole : user?.role;
  if (requiredRole && user && !(role && hasRole(role, requiredRole))) {
    return <Navigate to="/" replace />;
  }

  return <>{children}</>;
}
