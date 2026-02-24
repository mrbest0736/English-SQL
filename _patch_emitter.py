import sys

path = 'src/emitter_c.go'
with open(path, encoding='utf-8', errors='replace') as f:
    content = f.read()

# Insert new struct fields before the closing brace of Emitter struct
OLD_STRUCT_END = '\tdebugMode bool               // current debug flag\n\tdryRun    bool               // emit dry-run prints instead of real calls\n}'
NEW_STRUCT_END = '''\tdebugMode bool               // current debug flag
\tdryRun    bool               // emit dry-run prints instead of real calls
\t// Interned symbol table - maps name -> integer ID for O(1) int comparison.
\tsymIntern []string
\tsymIndex  map[string]int
\t// Precompiled regex - maps pattern string -> unique index.
\tregexIndex map[string]int
\tregexList  []string
}'''

if OLD_STRUCT_END in content:
    content = content.replace(OLD_STRUCT_END, NEW_STRUCT_END, 1)
    print("replaced struct end")
else:
    # Try with different whitespace (file may use spaces not tabs)
    OLD2 = '        debugMode bool               // current debug flag\n        dryRun    bool               // emit dry-run prints instead of real calls\n}'
    NEW2 = '        debugMode bool               // current debug flag\n        dryRun    bool               // emit dry-run prints instead of real calls\n        // Interned symbol table - maps name -> integer ID for O(1) int comparison.\n        symIntern []string\n        symIndex  map[string]int\n        // Precompiled regex - maps pattern string -> unique index.\n        regexIndex map[string]int\n        regexList  []string\n}'
    if OLD2 in content:
        content = content.replace(OLD2, NEW2, 1)
        print("replaced struct end (spaces)")
    else:
        print("ERROR: could not find struct end")
        sys.exit(1)

# Update NewEmitter to initialize new fields
OLD_NEW = '\t\tw:         w,\n\t\tsymTable:  map[string]SymKind{},\n\t\ttaskNames: map[string]string{},\n\t}'
NEW_NEW = '''\t\tw:          w,
\t\tsymTable:   map[string]SymKind{},
\t\ttaskNames:  map[string]string{},
\t\tsymIndex:   map[string]int{},
\t\tregexIndex: map[string]int{},
\t}'''

if OLD_NEW in content:
    content = content.replace(OLD_NEW, NEW_NEW, 1)
    print("replaced NewEmitter")
else:
    OLD_NEW2 = '                w:         w,\n                symTable:  map[string]SymKind{},\n                taskNames: map[string]string{},\n        }'
    NEW_NEW2 = '                w:          w,\n                symTable:   map[string]SymKind{},\n                taskNames:  map[string]string{},\n                symIndex:   map[string]int{},\n                regexIndex: map[string]int{},\n        }'
    if OLD_NEW2 in content:
        content = content.replace(OLD_NEW2, NEW_NEW2, 1)
        print("replaced NewEmitter (spaces)")
    else:
        print("ERROR: could not find NewEmitter body")
        sys.exit(1)

# Add helper methods after SetDryRun line
HELPERS = '''
// internSym returns the integer ID for a variable name, assigning a new one
// if this is the first time the name is seen.
func (e *Emitter) internSym(name string) int {
\tif id, ok := e.symIndex[name]; ok {
\t\treturn id
\t}
\tid := len(e.symIntern)
\te.symIntern = append(e.symIntern, name)
\te.symIndex[name] = id
\treturn id
}

// symKind is a fast lookup that also interns the name.
func (e *Emitter) symKind(name string) SymKind {
\te.internSym(name)
\treturn e.symTable[name]
}

// regexID returns the precompiled-regex index for pattern p, registering it
// on first use so emitRegexPreamble() can emit the static regex_t array.
func (e *Emitter) regexID(pattern string) int {
\tif id, ok := e.regexIndex[pattern]; ok {
\t\treturn id
\t}
\tid := len(e.regexList)
\te.regexList = append(e.regexList, pattern)
\te.regexIndex[pattern] = id
\treturn id
}

'''

SETDRYRUN = '// SetDryRun puts the emitter in dry-run mode.'
if SETDRYRUN in content:
    content = content.replace(SETDRYRUN, HELPERS + SETDRYRUN, 1)
    print("inserted helper methods")
else:
    print("ERROR: could not find SetDryRun")
    sys.exit(1)

with open(path, 'w', encoding='utf-8') as f:
    f.write(content)
print("done")
