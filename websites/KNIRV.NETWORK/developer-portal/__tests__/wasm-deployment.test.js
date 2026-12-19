/**
 * Tests for WASM Deployment Documentation
 * Validates wasm-deployment.html against the real `knirv wasm` subcommands
 * (KNIRV_CORP/packages/cli/cmd/wasm.go: run, validate, info, connect).
 */

const fs = require('fs');
const path = require('path');

describe('WASM Deployment Documentation', () => {
  let deploymentPageContent;

  beforeAll(() => {
    const deploymentPagePath = path.join(__dirname, '../wasm-deployment.html');
    deploymentPageContent = fs.readFileSync(deploymentPagePath, 'utf8');
  });

  describe('Documentation Content', () => {
    it('should contain the WASM deployment section', () => {
      expect(deploymentPageContent).toContain('WASM Agent Core Build Deployment Sequence');
      expect(deploymentPageContent).toContain('WebAssembly');
    });

    it('should document all four subcommands', () => {
      expect(deploymentPageContent).toContain('<code>run</code>');
      expect(deploymentPageContent).toContain('<code>validate</code>');
      expect(deploymentPageContent).toContain('<code>info</code>');
      expect(deploymentPageContent).toContain('<code>connect</code>');
    });

    it('should include the command reference section', () => {
      expect(deploymentPageContent).toContain('Command Reference');
      expect(deploymentPageContent).toContain('knirv wasm &lt;subcommand&gt;');
    });
  });

  describe('Run subcommand', () => {
    it('should document the run command syntax and required file flag', () => {
      expect(deploymentPageContent).toContain('knirv wasm run --file ./agent.wasm');
      expect(deploymentPageContent).toContain('<code>--file</code> (required)');
    });

    it('should document runtime choices and default', () => {
      expect(deploymentPageContent).toContain('<code>--runtime</code>');
      expect(deploymentPageContent).toContain('<code>wasmtime</code> (default) or <code>wasmer</code>');
    });

    it('should document function, timeout and connect-to flags with defaults', () => {
      expect(deploymentPageContent).toContain('<code>--function</code>');
      expect(deploymentPageContent).toContain('Default <code>main</code>');
      expect(deploymentPageContent).toContain('<code>--timeout</code>');
      expect(deploymentPageContent).toContain('Default <code>30</code>');
      expect(deploymentPageContent).toContain('<code>--connect-to</code>');
      expect(deploymentPageContent).toContain('<code>--verbose</code>');
    });
  });

  describe('Validate subcommand', () => {
    it('should document the validate command syntax', () => {
      expect(deploymentPageContent).toContain('knirv wasm validate --file ./agent.wasm --check-exports --check-imports');
    });

    it('should state the wasmtime PATH dependency', () => {
      expect(deploymentPageContent).toContain('wasmtime --validate');
      expect(deploymentPageContent).toContain('must be on your PATH');
    });

    it('should document the check flags', () => {
      expect(deploymentPageContent).toContain('<code>--check-exports</code>');
      expect(deploymentPageContent).toContain('<code>--check-imports</code>');
      expect(deploymentPageContent).toContain('<code>--check-memory</code>');
    });
  });

  describe('Info subcommand', () => {
    it('should document the info command syntax', () => {
      expect(deploymentPageContent).toContain('knirv wasm info --file ./agent.wasm');
    });

    it('should document the show flags', () => {
      expect(deploymentPageContent).toContain('<code>--show-exports</code>');
      expect(deploymentPageContent).toContain('<code>--show-imports</code>');
      expect(deploymentPageContent).toContain('<code>--show-memory</code>');
    });
  });

  describe('Connect subcommand', () => {
    it('should document the connect command syntax', () => {
      expect(deploymentPageContent).toContain('knirv wasm connect --url ws://localhost:8080/wasm --module-id agent123 --method invoke');
    });

    it('should mark url, module-id and method as required', () => {
      expect(deploymentPageContent).toContain('<code>--url</code> (required)');
      expect(deploymentPageContent).toContain('<code>--module-id</code> (required)');
      expect(deploymentPageContent).toContain('<code>--method</code> (required)');
    });

    it('should document the args and timeout flags', () => {
      expect(deploymentPageContent).toContain('<code>--args</code>');
      expect(deploymentPageContent).toContain('<code>--timeout</code>');
    });
  });

  describe('Typical Sequence', () => {
    it('should show validate, info and run in order', () => {
      const validateIdx = deploymentPageContent.indexOf('knirv wasm validate --file ./agent.wasm\n');
      const infoIdx = deploymentPageContent.indexOf('knirv wasm info --file ./agent.wasm\n');
      const runIdx = deploymentPageContent.indexOf('knirv wasm run --file ./agent.wasm --args');
      expect(validateIdx).toBeGreaterThan(-1);
      expect(infoIdx).toBeGreaterThan(validateIdx);
      expect(runIdx).toBeGreaterThan(infoIdx);
    });
  });

  describe('Undocumented commands are absent', () => {
    it('should not document commands the CLI does not have', () => {
      expect(deploymentPageContent).not.toContain('knirv build');
      expect(deploymentPageContent).not.toContain('knirv deploy');
      expect(deploymentPageContent).not.toContain('knirv status --deployment-id');
      expect(deploymentPageContent).not.toContain('--target=wasm');
    });
  });
});
