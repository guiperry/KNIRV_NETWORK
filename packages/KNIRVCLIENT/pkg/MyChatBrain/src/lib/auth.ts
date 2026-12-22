import { getNebulaDBHelper } from '@/db/nebuladb-helper';
import bcrypt from 'bcryptjs';
import jwt from 'jsonwebtoken';
import { randomBytes } from 'crypto';
import fs from 'fs';
import path from 'path';
import { cookies } from 'next/headers';
import { NextRequest, NextResponse } from 'next/server';
import type { DbUser } from '../types';
import { initializeDatabase } from '@/db/nebuladb';

// C7.2 (B2): the signing secret is JWT_SECRET when it is set. Otherwise it is a
// per-install secret kept in the data directory (file mode 0600), created once
// on first use. There is no built-in default. Read on use, so importing this
// module during build does not need a secret.
let cachedSecret: string | undefined;

function jwtSecret(): string {
  if (cachedSecret) {
    return cachedSecret;
  }
  const fromEnv = process.env.JWT_SECRET;
  if (fromEnv) {
    cachedSecret = fromEnv;
    return cachedSecret;
  }

  const dataDir = process.env.CHATBRAIN_DATA_DIR || path.join(process.cwd(), 'data');
  const secretFile = path.join(dataDir, 'jwt.secret');
  try {
    cachedSecret = fs.readFileSync(secretFile, 'utf8').trim();
  } catch {
    fs.mkdirSync(dataDir, { recursive: true, mode: 0o700 });
    const created = randomBytes(32).toString('hex');
    try {
      // 'wx' fails if another process created the file first; then read theirs.
      fs.writeFileSync(secretFile, created, { mode: 0o600, flag: 'wx' });
      cachedSecret = created;
    } catch (error: any) {
      if (error?.code !== 'EEXIST') {
        throw error;
      }
      cachedSecret = fs.readFileSync(secretFile, 'utf8').trim();
    }
  }

  if (!cachedSecret) {
    throw new Error(`per-install JWT secret at ${secretFile} is empty; delete it to regenerate`);
  }
  return cachedSecret;
}

// Hash a password
export async function hashPassword(password: string): Promise<string> {
  const salt = await bcrypt.genSalt(10);
  return bcrypt.hash(password, salt);
}

// Compare a password with a hash
export async function comparePasswords(password: string, hash: string): Promise<boolean> {
  return bcrypt.compare(password, hash);
}

// Create a JWT token
export function createToken(userId: number): string {
  return jwt.sign({ userId }, jwtSecret(), { expiresIn: '7d' });
}

// Verify a JWT token
export function verifyToken(token: string): { userId: number } | null {
  try {
    const decoded = jwt.verify(token, jwtSecret()) as { userId: number };
    return decoded;
  } catch (error) {
    return null;
  }
}

// Get the current user from a request
export async function getCurrentUser(req: NextRequest): Promise<any> {
  const cookieStore = cookies();
  const token = cookieStore.get('gemini-auth-token')?.value;

  if (!token) {
    return null;
  }

  const decoded = verifyToken(token);
  if (!decoded) {
    return null;
  }

  try {
    await initializeDatabase();
    const dbHelper = await getNebulaDBHelper();
    const user = await dbHelper.getUser(decoded.userId);

    if (!user) {
      return null;
    }

    const { password, ...userWithoutPassword } = user;
    return userWithoutPassword;
  } catch (error) {
    console.error('Error getting current user:', error);
    return null;
  }
}

// Middleware to protect routes
export async function authMiddleware(req: NextRequest): Promise<NextResponse | null> {
  const user = await getCurrentUser(req);

  if (!user) {
    return NextResponse.redirect(new URL('/login', req.url));
  }

  return null;
}

// Logout a user
export function logout(): void {
  const cookieStore = cookies();
  cookieStore.delete('gemini-auth-token');
}
