import { KNIRVSERVERClient } from '../../../src/services/KNIRVSERVERClient';

const clientWith = (post: jest.Mock) => {
  const c = new KNIRVSERVERClient();
  (c as unknown as { client: { post: jest.Mock } }).client = { post };
  return c;
};

const body = { error_type: 'build_failure', description: 'd' };

describe('registerNetworkErrorNodeOutcome', () => {
  it('parses originator outcome', async () => {
    const post = jest.fn().mockResolvedValue({ data: { success: true, data: { error_node_id: 'en-1', role: 'originator', originator_dve_id: 'dve-a', announcement_ref: 'ab' } } });
    const out = await clientWith(post).registerNetworkErrorNodeOutcome(body);
    expect(out).toEqual({ errorNodeId: 'en-1', role: 'originator', originatorDveId: 'dve-a', announcementRef: 'ab' });
    expect(post).toHaveBeenCalledWith('/api/error-nodes', body);
  });

  it('parses witness outcome', async () => {
    const post = jest.fn().mockResolvedValue({ data: { success: true, data: { error_node_id: 'en-2', role: 'witness', originator_dve_id: 'dve-z' } } });
    const out = await clientWith(post).registerNetworkErrorNodeOutcome(body);
    expect(out.role).toBe('witness');
    expect(out.originatorDveId).toBe('dve-z');
  });

  it('unknown role becomes null', async () => {
    const post = jest.fn().mockResolvedValue({ data: { success: true, data: { error_node_id: 'en-3', role: 'admin' } } });
    const out = await clientWith(post).registerNetworkErrorNodeOutcome(body);
    expect(out.role).toBeNull();
    expect(out.originatorDveId).toBeNull();
  });

  it('legacy string method still returns the id', async () => {
    const post = jest.fn().mockResolvedValue({ data: { success: true, data: { error_node_id: 'en-4' } } });
    await expect(clientWith(post).registerNetworkErrorNode(body)).resolves.toBe('en-4');
  });

  it('throws when response has no error_node_id', async () => {
    const post = jest.fn().mockResolvedValue({ data: { success: true, data: {} } });
    await expect(clientWith(post).registerNetworkErrorNodeOutcome(body)).rejects.toThrow('no error_node_id');
  });
});
