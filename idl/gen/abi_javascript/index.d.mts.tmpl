// Declarations for the application-model core (index.mjs, mcp.mjs).
import type {Readable, Writable} from 'node:stream';
import type {CommandClass, ContextRef, Description, FieldRole, JsonRecords, RevealStyle} from '../js/abstraction/facade/appmodel/index.d.mts';
import type {ActivationVerb, HostActivationResult} from '../js/abstraction/facade/applications/index.d.mts';

/** A JSON Schema object in the shared native core's accepted subset. */
export type Schema = Record<string, unknown> | boolean;

/** The eight command classes (FAC-M9). */
export declare const classes: readonly CommandClass[];

/** The binding tools and their classes (FAC-M15). */
export declare const toolClasses: Readonly<Record<'app_describe' | 'app_contexts' | 'app_read' | 'app_changes' | 'app_reveal' | 'app_undo' | 'app_job', CommandClass>>;

/** Per-context bounds (FAC-M14), in ContextBounds' ranges. */
export interface Bounds {
  snapshotBytes: number;
  changeBytes: number;
  retainedRevisions: number;
  pendingProposals: number;
  callsInFlight: number;
}
export declare const defaultBounds: Readonly<Bounds>;

export interface AppModelOptions {
  /** The applications@2 instance handle, or the application's own instance name without OA. */
  instance: string;
  /** Members of the generated `extensions`: collection_delta, undo, proposal, async. */
  extensions?: string[];
  bounds?: Partial<Bounds>;
  /** Deliberate source-fixture component override; normal installs select the optional package. */
  native?: object;
}

export interface KindSpec {
  name: string;
  title?: string;
  /** JSON Schema of an entity's properties. */
  schema?: Schema;
  /** Each property's role; a property left out is ordinary. */
  fields?: Record<string, FieldRole>;
}

/** What a command's apply or propose receives beside its arguments. */
export interface CallInfo {
  context: Context;
  revision: string;
  /**
   * True when the gateway marked this call as the person's, made through
   * OA's Panel; only an instance whose description lists the extension
   * by_person receives the mark (FAC-M9, FAC-M14).
   */
  byPerson: boolean;
}

/** What a command's apply receives beside its arguments. */
export interface ApplyInfo extends CallInfo {
  /**
   * A commit point whose step is this call's while its apply runs (FAC-M3,
   * FAC-M13); an apply that writes state after an await commits through it.
   * Returns the current revision.
   */
  commit(): string;
}

/** What an apply returns; undefined applies with no effects. */
export interface ApplyOutcome {
  /** The observed effects, a JSON object conforming to the output schema. */
  effects?: unknown;
  /** Reverses this apply in the application's own history; app_undo calls it (FAC-M13). */
  undo?: () => void | Promise<void>;
  /** For a long_running command: the work, resolving to its effects; a rejection's `reason` is the cause. Any other command's job answers unknown with reason internal. */
  job?: Promise<unknown>;
  /** A refusal with no effect: invalid, not_found, conflict, unsupported or exhausted (bound:daily_limit for a spend). Any other word answers unknown with reason internal (FAC-M11). */
  outcome?: 'invalid' | 'not_found' | 'conflict' | 'unsupported' | 'exhausted' | 'unknown';
  /** The refusal's reason; an application's own cause is app:<word>, and unknown passes only with it (FAC-M11). */
  reason?: string;
  /** One sentence of the application's fixed wording beside an app: reason, at most 256 bytes (FAC-M11). */
  detail?: string;
}

export interface CommandSpecInput {
  /** <kind>.<verb>; the kind is declared first. */
  name: string;
  title?: string;
  description?: string;
  class: CommandClass;
  /** JSON Schema of the arguments; {type: 'object'} by default. */
  input?: Schema;
  output?: Schema;
  targets?: string[];
  proposable?: boolean;
  undoable?: boolean;
  idempotent?: boolean;
  longRunning?: boolean;
  /** Evaluates without effect; returns a 1..1024-byte summary or an application refusal. A throw or invalid outcome answers unknown/internal (FAC-M10, FAC-M11). */
  propose?(args: any, info: CallInfo): string | (Required<Pick<ApplyOutcome, 'outcome'>> & Pick<ApplyOutcome, 'reason'>) | Promise<string | (Required<Pick<ApplyOutcome, 'outcome'>> & Pick<ApplyOutcome, 'reason'>)>;
  /** Runs inside one framework transaction (FAC-M3). A throw answers unknown with reason internal; its committed steps stay (FAC-M11). */
  apply?(args: any, info: ApplyInfo): ApplyOutcome | void | Promise<ApplyOutcome | void>;
}

/** One entity as the application's read function returns it (FAC-M4). */
export interface EntitySource {
  id: string;
  kind: string;
  label?: string;
  parent?: string;
  properties?: Record<string, unknown>;
}

export interface CollectionSource {
  parent?: string;
  kind: string;
  ids: string[];
}

export interface SelectionSource {
  view: string;
  entities: string[];
  focus?: string;
}

export interface ContextOptions {
  /** The application's name for the document, 1..64 bytes. */
  context: string;
  title?: string;
  /** Reads the context's current state; called at every commit point and read. */
  read(): {entities?: EntitySource[]; collections?: CollectionSource[]};
  /** The person's selections, per view (FAC-M8). */
  selections?(): SelectionSource[];
  /** Draws attention to entities (FAC-M12). */
  reveal?(ids: string[], style: RevealStyle): void | Promise<void>;
}

export interface Proposal {
  id: string;
  command: string;
  arguments: unknown;
  summary: string;
  revision: string;
}

/** One answer of the core: the record type's name in ./appmodel and the record. */
export interface Answer<K extends keyof JsonRecords = keyof JsonRecords> {
  kind: K;
  value: JsonRecords[K];
}

export declare class Context {
  readonly name: string;
  readonly title: string;
  readonly epoch: string;
  readonly revision: string;
  readonly ref: ContextRef;
  readonly pending: Proposal[];
  /**
   * A commit point: one revision step when the projection changed, the
   * running call's in its apply's synchronous part and the person's otherwise.
   * Returns the current revision.
   */
  commit(): string;
  /** The context shows another document: a new epoch. */
  replace(): void;
  /** The context is gone; later calls naming it read not_found. */
  close(): void;
  /** The context stopped answering: calls naming it read unavailable with this app:<word> reason and sentence for the rest of its epoch (FAC-M11). */
  closeCause(reason: string, detail?: string): void;
  onProposals(listener: (pending: Proposal[]) => void): () => void;
  dismiss(id: string): void;
  /** The person applies a proposal; resolves to the revision after it, or null. */
  applyProposal(id: string): Promise<string | null>;
  /** The person reversed an undo group with the application's own undo. */
  reversed(group: string): void;
}

export declare class AppModel {
  readonly instance: string;
  readonly extensions: string[];
  readonly bounds: Bounds;
  readonly closed: boolean;
  kind(spec: KindSpec): this;
  /** Throws a TypeError whose message is <flag>:<name> for a command its class does not allow. */
  command(spec: CommandSpecInput): this;
  /** Withdraws a kind no command names and no open context holds; otherwise throws a TypeError `kind:<name>`. */
  withdrawKind(name: string): this;
  /** Withdraws a command; its pending proposals stop waiting. Throws a TypeError `command:<name>` for an unknown name. */
  withdrawCommand(name: string): this;
  /** Opens a context; `context.close()` withdraws it. */
  context(options: ContextOptions): Context;
  /** Calls the listener after every revision step. */
  onCommit(listener: (context: Context) => void): () => void;
  /** Calls the listener whenever a reader must read the context again: a revision step, a replace or a close. */
  onUpdate(listener: (context: Context) => void): () => void;
  /** Calls the listener with `tools` when a kind or command is declared or withdrawn, `contexts` when a context opens or closes. */
  onRegistry(listener: (what: 'tools' | 'contexts') => void): () => void;
  close(): void;
  describe(): Description;
  /** Releases a quiescent component; refuses while callbacks or waits remain owned. */
  dispose(): void;
  serves(tool: string): boolean;
  refusal(tool: string, outcome: string, reason: string, revision?: string, context?: ContextRef | null): Answer;
  /** Answers one call of a binding tool or command whose arguments are the JSON bytes `raw`. */
  call(tool: string, raw?: Uint8Array): Promise<Answer>;
}

export declare function createAppModel(options: AppModelOptions): AppModel;

/** The MCP protocol versions the stdio subset answers, newest first: 2026-07-28 through server/discover, the others through initialize. */
export declare const protocolVersions: readonly string[];

export interface McpTool {
  name: string;
  title?: string;
  description: string;
  inputSchema: Record<string, unknown>;
  annotations: {readOnlyHint: boolean; destructiveHint: boolean; idempotentHint: boolean; openWorldHint: boolean};
  _meta?: Record<string, unknown>;
}

export declare function hints(cls: CommandClass, idempotent?: boolean): McpTool['annotations'];
export declare function toolList(app: AppModel): McpTool[];
export declare function toolResult(answer: Answer): {content: {type: 'text'; text: string}[]; structuredContent: unknown; isError: boolean};

export declare class McpSession {
  constructor(app: AppModel, info: {name: string; version?: string; activation?: HostActivation}, send: (message: unknown) => void);
  /** Answers one line's bytes: a JSON-RPC response, or null. */
  receive(line: Uint8Array): Promise<unknown | null>;
  close(): void;
}

/** Serves an application over MCP stdio until input ends. */
export declare function serveStdio(app: AppModel, options: {name: string; version?: string; input?: Readable; output?: Writable}): McpSession;

/** Explicit native recipe entry; callbacks use IPC-F1 and retire only owned mediation. */
export interface HostActivation {
  application: string;
  verbs: readonly ActivationVerb[];
  handlers: Record<string, (payload: Uint8Array) => HostActivationResult | Promise<HostActivationResult>>;
}
export declare function serveOwnedFrames(app: AppModel, options: {name: string; version?: string; frames: AsyncIterable<Uint8Array>; writeFrame: (body: Uint8Array) => Promise<void>; retire: () => void; activation?: HostActivation}): Promise<void>;
