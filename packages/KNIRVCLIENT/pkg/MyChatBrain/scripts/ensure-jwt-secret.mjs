// C7.2: per-install JWT secret.
// Creates the secret once in CHATBRAIN_DATA_DIR/jwt.secret (mode 0600) and writes
// JWT_SECRET into .env.local (mode 0600). The Edge middleware reads only the
// environment, so this file is how the secret reaches it. Does nothing when
// JWT_SECRET is already set in the environment or in .env.local.
import { promises as fs } from 'fs';
import path from 'path';
import { randomBytes } from 'crypto';

const root = process.cwd();
const envFile = path.join(root, '.env.local');
const dataDir = process.env.CHATBRAIN_DATA_DIR || path.join(root, 'data');
const secretFile = path.join(dataDir, 'jwt.secret');

async function readOptional(file) {
  try {
    return await fs.readFile(file, 'utf8');
  } catch (error) {
    if (error.code === 'ENOENT') return null;
    throw error;
  }
}

if (process.env.JWT_SECRET) process.exit(0);

const envText = (await readOptional(envFile)) ?? '';
if (/^JWT_SECRET=\S/m.test(envText)) process.exit(0);

let secret = (await readOptional(secretFile))?.trim();
if (!secret) {
  secret = randomBytes(32).toString('hex');
  await fs.mkdir(dataDir, { recursive: true, mode: 0o700 });
  await fs.writeFile(secretFile, secret, { mode: 0o600 });
}

const separator = envText === '' || envText.endsWith('\n') ? '' : '\n';
await fs.writeFile(envFile, `${envText}${separator}JWT_SECRET=${secret}\n`, { mode: 0o600 });
console.log('ensure-jwt-secret: per-install JWT_SECRET written to .env.local');
