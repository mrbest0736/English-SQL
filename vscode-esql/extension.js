// English-SQL VS Code Extension – extension.js
// Wires up:
//   1. The LSP client (english-sql --lsp on stdio)
//   2. Run/Check/Format/AST commands via integrated terminal
//   3. Document formatting provider backed by `english-sql fmt`
//   4. Status-bar item showing current mode and target

'use strict';

const vscode = require('vscode');
const path   = require('path');
const {
  LanguageClient,
  TransportKind,
} = require('vscode-languageclient/node');

/** @type {LanguageClient | undefined} */
let client;

/** @type {vscode.StatusBarItem} */
let statusBar;

// ---------------------------------------------------------------------------
// Activation
// ---------------------------------------------------------------------------
function activate(context) {
  const cfg = vscode.workspace.getConfiguration('esql');

  // Status bar
  statusBar = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Left, 10);
  statusBar.command = 'esql.openREPL';
  updateStatusBar();
  statusBar.show();
  context.subscriptions.push(statusBar);

  // LSP
  if (cfg.get('lsp.enable')) {
    startLSP(context, cfg);
  }

  // Commands
  context.subscriptions.push(
    vscode.commands.registerCommand('esql.runFile',    () => runFile(false)),
    vscode.commands.registerCommand('esql.checkFile',  () => runCheck()),
    vscode.commands.registerCommand('esql.formatFile', () => runFmt()),
    vscode.commands.registerCommand('esql.showAST',    () => showAST()),
    vscode.commands.registerCommand('esql.openREPL',   () => openREPL()),
  );

  // Document formatter (ties into Format Document / save-on-format)
  context.subscriptions.push(
    vscode.languages.registerDocumentFormattingEditProvider('esql', {
      async provideDocumentFormattingEdits(doc) {
        return formatDocument(doc);
      }
    })
  );

  // Re-draw status bar when config changes
  context.subscriptions.push(
    vscode.workspace.onDidChangeConfiguration(e => {
      if (e.affectsConfiguration('esql')) updateStatusBar();
    })
  );
}

// ---------------------------------------------------------------------------
// Deactivation
// ---------------------------------------------------------------------------
function deactivate() {
  if (client) return client.stop();
}

// ---------------------------------------------------------------------------
// LSP client
// ---------------------------------------------------------------------------
function startLSP(context, cfg) {
  const exe = cfg.get('executablePath') || 'english-sql';

  const serverOptions = {
    command: exe,
    args:    ['--lsp'],
    transport: TransportKind.stdio,
  };

  const clientOptions = {
    documentSelector: [{ scheme: 'file', language: 'esql' }],
    synchronize: {
      fileEvents: vscode.workspace.createFileSystemWatcher('**/*.esql'),
    },
    traceOutputChannel: vscode.window.createOutputChannel('English-SQL LSP Trace'),
  };

  const traceLevel = cfg.get('lsp.trace') || 'off';
  client = new LanguageClient('esql', 'English-SQL Language Server', serverOptions, clientOptions);
  client.setTrace(traceLevel);
  client.start();
  context.subscriptions.push({ dispose: () => client && client.stop() });
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------
function esqlExe() {
  return vscode.workspace.getConfiguration('esql').get('executablePath') || 'english-sql';
}

function activeFilePath() {
  const editor = vscode.window.activeTextEditor;
  return editor ? editor.document.fileName : null;
}

function modeFlag() {
  const mode = vscode.workspace.getConfiguration('esql').get('mode') || 'default';
  if (mode === 'default') return '';
  return `--${mode}`;
}

function targetFlag() {
  const t = vscode.workspace.getConfiguration('esql').get('target') || 'c';
  return `--target ${t}`;
}

function updateStatusBar() {
  const cfg = vscode.workspace.getConfiguration('esql');
  const mode   = cfg.get('mode')   || 'default';
  const target = cfg.get('target') || 'c';
  statusBar.text    = `$(zap) esql [${mode}/${target}]`;
  statusBar.tooltip = 'Click to open English-SQL REPL';
}

// ---------------------------------------------------------------------------
// Run file
// ---------------------------------------------------------------------------
function runFile(dryRun) {
  const file = activeFilePath();
  if (!file) {
    vscode.window.showWarningMessage('No active .esql file.');
    return;
  }
  const extra = dryRun ? '--dry-run' : '';
  const mode  = modeFlag();
  const tgt   = targetFlag();
  const parts = [esqlExe(), mode, tgt, extra, `"${file}"`].filter(Boolean);
  const terminal = getOrCreateTerminal();
  terminal.show(true);
  terminal.sendText(parts.join(' '));
}

// ---------------------------------------------------------------------------
// Check file ( --check only )
// ---------------------------------------------------------------------------
function runCheck() {
  const file = activeFilePath();
  if (!file) return;
  const mode  = modeFlag();
  const parts = [esqlExe(), mode, '--check', `"${file}"`].filter(Boolean);
  const terminal = getOrCreateTerminal();
  terminal.show(true);
  terminal.sendText(parts.join(' '));
}

// ---------------------------------------------------------------------------
// Format file via `english-sql fmt <file>` then replace buffer
// ---------------------------------------------------------------------------
async function runFmt() {
  const editor = vscode.window.activeTextEditor;
  if (!editor || editor.document.languageId !== 'esql') return;
  const edits = await formatDocument(editor.document);
  if (edits && edits.length > 0) {
    const wse = new vscode.WorkspaceEdit();
    edits.forEach(e => wse.replace(editor.document.uri, e.range, e.newText));
    await vscode.workspace.applyEdit(wse);
  } else {
    vscode.window.showInformationMessage('English-SQL: file already formatted.');
  }
}

async function formatDocument(doc) {
  // Call `english-sql fmt --stdin` with the document text and get back formatted output.
  const { execSync } = require('child_process');
  const text = doc.getText();
  try {
    const formatted = execSync(`${esqlExe()} fmt --stdin`, {
      input:   text,
      timeout: 5000,
      encoding: 'utf8',
    });
    if (formatted === text) return [];
    const fullRange = new vscode.Range(
      doc.positionAt(0),
      doc.positionAt(text.length)
    );
    return [vscode.TextEdit.replace(fullRange, formatted)];
  } catch (err) {
    vscode.window.showErrorMessage(`esql fmt failed: ${err.message}`);
    return [];
  }
}

// ---------------------------------------------------------------------------
// Show AST in a new editor tab
// ---------------------------------------------------------------------------
function showAST() {
  const file = activeFilePath();
  if (!file) return;
  const { execSync } = require('child_process');
  try {
    const ast = execSync(`${esqlExe()} --ast "${file}"`, { encoding: 'utf8', timeout: 5000 });
    vscode.workspace.openTextDocument({ content: ast, language: 'plaintext' }).then(d =>
      vscode.window.showTextDocument(d, { preview: true, viewColumn: vscode.ViewColumn.Beside })
    );
  } catch (err) {
    vscode.window.showErrorMessage(`esql --ast failed: ${err.message}`);
  }
}

// ---------------------------------------------------------------------------
// REPL in integrated terminal
// ---------------------------------------------------------------------------
function openREPL() {
  const terminal = vscode.window.createTerminal('English-SQL REPL');
  terminal.show();
  terminal.sendText(esqlExe());
}

// ---------------------------------------------------------------------------
// Shared terminal
// ---------------------------------------------------------------------------
let _terminal;
function getOrCreateTerminal() {
  if (_terminal && _terminal.exitStatus === undefined) return _terminal;
  _terminal = vscode.window.createTerminal('English-SQL');
  return _terminal;
}

module.exports = { activate, deactivate };
