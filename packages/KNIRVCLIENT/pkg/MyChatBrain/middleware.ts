import { NextResponse } from 'next/server';
import type { NextRequest } from 'next/server';
import { jwtVerify } from 'jose';

// C7.2 (OQ-361 option A): the middleware verifies the token signature with jose,
// which runs on the Edge runtime. The secret is JWT_SECRET, which
// scripts/ensure-jwt-secret.mjs sets for this install. If it is missing every
// check fails closed.
const COOKIE = 'gemini-auth-token';

async function hasValidSession(token: string | undefined): Promise<boolean> {
  const secret = process.env.JWT_SECRET;
  if (!token || !secret) return false;
  try {
    // jwtVerify checks the signature and the exp claim.
    await jwtVerify(token, new TextEncoder().encode(secret), { algorithms: ['HS256'] });
    return true;
  } catch {
    return false;
  }
}

export async function middleware(request: NextRequest) {
  const token = request.cookies.get(COOKIE)?.value;
  const path = request.nextUrl.pathname;

  const protectedApis = [
    '/api/auth/me',
    '/api/auth/change-password',
    '/api/auth/logout',
    '/api/deleteChat',
    '/api/setenv',
    '/api/onboarding',
    '/api/memory',
    '/api/creator-sessions',
  ];

  if (protectedApis.some(p => path.startsWith(p))) {
    if (!token) {
      return NextResponse.json({ error: 'Authentication required' }, { status: 401 });
    }
    if (!(await hasValidSession(token))) {
      return NextResponse.json({ error: 'Token expired, please re-login' }, { status: 401 });
    }
    return NextResponse.next();
  }

  // Allow forgot-password and reset-password without auth
  if (path.startsWith('/api/auth/forgot-password') || path.startsWith('/api/auth/reset-password')) {
    return NextResponse.next();
  }

  if (path === '/') {
    if (!token) {
      return NextResponse.redirect(new URL('/login', request.url));
    }
    if (!(await hasValidSession(token))) {
      const response = NextResponse.redirect(new URL('/login?expired=true', request.url));
      response.cookies.delete(COOKIE);
      return response;
    }
    return NextResponse.next();
  }

  if (path === '/login' || path === '/register') {
    if (await hasValidSession(token)) {
      return NextResponse.redirect(new URL('/', request.url));
    }
    if (token) {
      const response = NextResponse.next();
      response.cookies.delete(COOKIE);
      return response;
    }
  }

  return NextResponse.next();
}

export const config = {
  matcher: [
    '/api/:path*',
    '/',
    '/login',
    '/register'
  ]
};
