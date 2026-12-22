import { NextResponse } from 'next/server';

// T-689 ruling (option A): the browser never holds DEEPSEEK_API_KEY. Calls come here,
// non-streaming. Accepts either { messages } (chat history) or legacy { prompt }.
type IncomingMessage = { role: 'system' | 'user' | 'assistant'; content: string };

export async function POST(request: Request) {
  try {
    const body = await request.json();
    const apiKey = process.env.DEEPSEEK_API_KEY;

    if (!apiKey) {
      return NextResponse.json(
        { error: 'DeepSeek API key not configured' },
        { status: 400 }
      );
    }

    const history: IncomingMessage[] = Array.isArray(body.messages)
      ? body.messages
      : [{ role: 'user', content: String(body.prompt ?? '') }];

    const messages: IncomingMessage[] = [];
    let system = typeof body.systemPrompt === 'string' ? body.systemPrompt : '';
    if (body.jsonSchema) {
      system = `${system}\nRespond only with JSON matching this JSON schema: ${JSON.stringify(body.jsonSchema)}`.trim();
    }
    if (system) messages.push({ role: 'system', content: system });
    messages.push(...history);

    const deepseekUrl = process.env.DEEPSEEK_BASE_URL || 'https://api.deepseek.com/v1/chat/completions';

    const requestBody: Record<string, unknown> = {
      model: 'deepseek-chat',
      messages,
      temperature: typeof body.temperature === 'number' ? body.temperature : 0.7,
    };
    if (typeof body.maxTokens === 'number') requestBody.max_tokens = body.maxTokens;
    if (body.jsonSchema) requestBody.response_format = { type: 'json_object' };

    const response = await fetch(deepseekUrl, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'Authorization': `Bearer ${apiKey}`
      },
      body: JSON.stringify(requestBody)
    });

    if (!response.ok) {
      const error = await response.text();
      throw new Error(`DeepSeek API error: ${error}`);
    }

    const data = await response.json();
    return NextResponse.json({
      response: data.choices[0]?.message?.content || 'No response from DeepSeek'
    });

  } catch (error: any) {
    return NextResponse.json(
      { error: error.message || 'Error processing DeepSeek request' },
      { status: 500 }
    );
  }
}
