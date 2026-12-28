/**
 * T-812 rev6: installs Node's real TextEncoder/TextDecoder before the SDK loads.
 *
 * config/jest.setup.js replaces the globals with jest.fn mocks whose decode()
 * calls Buffer.from(undefined). @knirv/sdk runs TextDecoder.decode at module
 * load, so any assignment that lives inside the test body runs too late: ES
 * imports are hoisted and evaluated first. This file is a side-effect import
 * and must be the FIRST import of the suite that uses the SDK.
 */
import { TextDecoder as NodeTextDecoder, TextEncoder as NodeTextEncoder } from 'util';

global.TextEncoder = NodeTextEncoder as never;
global.TextDecoder = NodeTextDecoder as never;
