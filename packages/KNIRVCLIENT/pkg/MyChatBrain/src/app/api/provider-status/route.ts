import { NextResponse } from 'next/server';

// C7.3: the browser asks whether a provider is configured. It never receives the key.
export async function GET() {
  return NextResponse.json({
    googleConfigured: Boolean(process.env.GOOGLE_API_KEY?.trim()),
    deepseekConfigured: Boolean(process.env.DEEPSEEK_API_KEY?.trim()),
  });
}
