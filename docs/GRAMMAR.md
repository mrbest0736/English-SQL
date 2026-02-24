# English-SQL — Formal Grammar (EBNF)

This document specifies the complete grammar for the English-SQL language.  
Terminal symbols appear in `UPPERCASE`; non-terminals appear in `snake_case`.  
Optional parts are enclosed in `[ … ]`.  Repetition is `{ … }`.  Alternatives use `|`.

---

## Token Reference

### Literals

| Token | Pattern | Example |
|-------|---------|---------|
| `STRING` | `"…"` — double-quoted, `\"` and `\\` escapes | `"hello"` |
| `NUMBER` | `[0-9]+(\.[0-9]+)?` | `42`, `3.14` |
| `IDENT` | `[a-zA-Z_][a-zA-Z0-9_]*` | `score`, `myVar` |
| `COMMENT` | `#` to end of line | `# remark` |
| `NEWLINE` | `\n` or `\r\n` | statement separator |
| `EOF` | end of input | |

### Punctuation

| Token | Character | Token | Character |
|-------|-----------|-------|-----------|
| `LBRACKET` | `[` | `RBRACKET` | `]` |
| `COLON` | `:` | — | — |

### Keywords (alphabetical)

`all`, `allow`, `and`, `append`, `as`, `ascending`, `by`, `call`, `compress`,
`concurrently`, `count`, `create`, `debug`, `define`, `delete`, `descending`,
`directory`, `divided`, `do`, `done`, `each`, `else`, `end`, `equal`, `every`,
`execute`, `expects`, `false`, `fetch`, `file`, `files`, `float`, `for`, `from`,
`get`, `greater`, `group`, `has`, `if`, `import`, `in`, `into`, `is`, `item`,
`join`, `key`, `less`, `list`, `map`, `module`, `modulo`, `move`, `multiplied`,
`network`, `new`, `not`, `number`, `of`, `off`, `on`, `or`, `parallel`,
`plus`, `pop`, `prepare`, `print`, `push`, `remove`, `repeat`, `return`,
`returns`, `rows`, `run`, `schema`, `set`, `show`, `sorted`, `task`, `text`,
`than`, `then`, `throw`, `times`, `to`, `top`, `true`, `try`, `catch`, `via`,
`version`, `where`, `with`, `write`

---

## Top-Level Grammar

```ebnf
program        ::= { statement NEWLINE } EOF ;

statement      ::= copy_stmt
                 | move_stmt
                 | delete_stmt
                 | list_stmt
                 | show_stmt
                 | print_stmt
                 | create_dir_stmt
                 | when_stmt
                 | set_stmt
                 | if_stmt
                 | repeat_stmt
                 | for_each_stmt
                 | define_task_stmt
                 | run_task_stmt
                 | write_stmt
                 | append_stmt
                 | count_stmt
                 | group_stmt
                 | join_stmt
                 | fetch_stmt
                 | compress_stmt
                 | import_stmt
                 | debug_stmt
                 | parallel_stmt
                 | call_stmt
                 | prepare_stmt
                 | execute_stmt
                 | return_stmt
                 | push_stmt
                 | pop_stmt
                 | get_item_stmt
                 | get_key_stmt
                 | set_key_stmt
                 | remove_key_stmt
                 | try_catch_stmt
                 | throw_stmt
                 | concurrently_stmt
                 | schema_stmt
                 | module_stmt
                 | allow_stmt ;
```

---

## File Operations

```ebnf
copy_stmt      ::= COPY string_expr TO string_expr ;

move_stmt      ::= MOVE string_expr TO string_expr ;

delete_stmt    ::= DELETE string_expr ;

list_stmt      ::= LIST FILES IN string_expr ;

compress_stmt  ::= COMPRESS string_expr INTO string_expr ;

fetch_stmt     ::= FETCH string_expr INTO string_expr ;
                   (* network capability required unless 'allow network' is declared *)
```

---

## Output

```ebnf
print_stmt     ::= PRINT arith_expr ;
```

---

## Directory Operations

```ebnf
create_dir_stmt ::= CREATE DIRECTORY string_expr ;
```

---

## CSV / Data Queries

```ebnf
show_stmt      ::= SHOW [ TOP NUMBER ] ALL ROWS FROM string_expr
                   [ WHERE condition ]
                   [ SORTED BY IDENT [ ASCENDING | DESCENDING ] ]
                   [ INTO string_expr ] ;

count_stmt     ::= COUNT ROWS FROM string_expr [ WHERE condition ] ;

group_stmt     ::= GROUP ROWS FROM string_expr BY IDENT ;

join_stmt      ::= JOIN string_expr WITH string_expr ON IDENT [ INTO string_expr ] ;
```

---

## Variables

```ebnf
set_stmt       ::= SET IDENT [ AS type_hint ] TO arith_expr ;

type_hint      ::= NUMBER | TEXT | BOOL | LIST | MAP | INT | FLOAT | TASK | IDENT ;
                   (* IDENT covers generic type parameters like T, U *)
```

---

## Control Flow

```ebnf
if_stmt        ::= IF condition THEN block [ ELSE block ] END ;

repeat_stmt    ::= REPEAT atom_expr TIMES DO block END ;

for_each_stmt  ::= FOR EACH FILE IN string_expr DO block END ;

when_stmt      ::= WHEN string_expr DO statement ;

block          ::= { statement NEWLINE } ;
```

---

## Tasks (Functions)

### Definition

```ebnf
define_task_stmt ::= DEFINE TASK STRING
                     [ LBRACKET type_param_list RBRACKET ]
                     [ WITH param_list ]
                     [ RETURNS type_hint ]
                     AS block END ;

type_param_list ::= IDENT { AND IDENT } ;
                    (* generic type parameters: T, U, K, V, etc. *)

param_list     ::= param_def { AND param_def } ;

param_def      ::= type_hint IDENT ;
                   (* type first, then name: e.g.  number score  or  T item *)
```

### Invocation

```ebnf
run_task_stmt  ::= RUN TASK ( STRING | VIA IDENT )
                   [ LBRACKET type_arg_list RBRACKET ]
                   [ WITH arith_expr { AND arith_expr } ] ;

type_arg_list  ::= type_hint { AND type_hint } ;
                   (* concrete type arguments for generic tasks: e.g. [number] or [text] *)

return_stmt    ::= RETURN arith_expr ;
```

---

## Write Operations

```ebnf
write_stmt     ::= WRITE arith_expr TO string_expr ;

append_stmt    ::= APPEND arith_expr TO string_expr ;
```

---

## Module System

```ebnf
module_stmt    ::= MODULE STRING [ VERSION STRING ] ;
                   (* declares module identity; must appear at top of file *)

import_stmt    ::= IMPORT string_expr ;
                   (* loads another .esql file at compile/check time *)

allow_stmt     ::= ALLOW cap_name { AND cap_name } ;
                   (* declares runtime capabilities: file_read, file_write,
                      file_delete, network, exec, compress *)

call_stmt      ::= CALL STRING ( STRING | IDENT )
                   [ WITH arith_expr { AND arith_expr } ] ;
                   (* calls a function from an imported module *)
```

---

## Collections

### Lists

```ebnf
push_stmt      ::= PUSH arith_expr ONTO IDENT ;

pop_stmt       ::= POP FROM IDENT ;

get_item_stmt  ::= GET ITEM arith_expr FROM IDENT ;
                   (* result stored in built-in "item" variable *)
```

### Maps

```ebnf
get_key_stmt   ::= GET KEY arith_expr FROM IDENT ;

set_key_stmt   ::= SET KEY arith_expr IN IDENT TO arith_expr ;

remove_key_stmt ::= REMOVE KEY arith_expr FROM IDENT ;
```

---

## Error Handling

```ebnf
try_catch_stmt ::= TRY block CATCH IDENT block END ;
                   (* IDENT names the error variable inside the catch block *)

throw_stmt     ::= THROW arith_expr ;
```

---

## Concurrency

```ebnf
parallel_stmt  ::= PARALLEL DO block { AND block } END ;
                   (* branches run in separate goroutines; all must finish *)

concurrently_stmt ::= CONCURRENTLY block { AND block } DONE ;
                      (* structured nursery: all branches start; all must finish *)
```

---

## Schema Declarations

```ebnf
schema_stmt    ::= SCHEMA STRING EXPECTS col_def { col_def } ;

col_def        ::= IDENT COLON IDENT
                 | IDENT IDENT ;
                 (* name:type  or  name type — type defaults to "text" if omitted *)
```

---

## Debugging

```ebnf
debug_stmt     ::= DEBUG ( ON | OFF ) ;
```

---

## Prepare / Execute (Named Scripts)

```ebnf
prepare_stmt   ::= PREPARE STRING AS block END ;

execute_stmt   ::= EXECUTE STRING ;
```

---

## Arithmetic Expressions

```ebnf
arith_expr     ::= atom_expr
                 { ( PLUS | MINUS | TIMES | DIVIDED BY | MULTIPLIED BY | MODULO )
                   atom_expr } ;

atom_expr      ::= NUMBER
                 | STRING
                 | IDENT
                 | TRUE                           (* numeric 1 *)
                 | FALSE                          (* numeric 0 *)
                 | NEW LIST
                 | NEW MAP
                 | LENGTH OF atom_expr
                 | UPPER OF atom_expr
                 | LOWER OF atom_expr
                 | CONCAT OF atom_expr AND atom_expr
                 | SUBSTR OF atom_expr FROM atom_expr LENGTH atom_expr
                 | CONTAINS OF atom_expr AND atom_expr
                 | SPLIT OF atom_expr BY atom_expr
                 | GET ITEM atom_expr FROM IDENT
                 | GET KEY atom_expr FROM IDENT
                 | CAST atom_expr AS type_hint ;

string_expr    ::= STRING | IDENT ;
```

---

## Conditions

```ebnf
condition      ::= simple_cond { ( AND | OR ) simple_cond } ;

simple_cond    ::= NOT simple_cond
                 | IDENT HAS KEY arith_expr
                 | operand comparator arith_expr ;

operand        ::= IDENT | NUMBER | STRING ;

comparator     ::= IS GREATER THAN
                 | IS LESS THAN
                 | IS EQUAL TO
                 | IS NOT EQUAL TO
                 | IS NOT
                 | IS ;
```

---

## Precedence Notes

1. `NOT` binds tighter than `AND`, which binds tighter than `OR` in conditions.
2. Arithmetic is left-associative at equal precedence (no explicit grouping with parentheses).
3. `DIVIDED BY` / `MULTIPLIED BY` have the same precedence as `TIMES` and `MODULO`.
4. `atom_expr` is non-recursive for the `TIMES` operator — this prevents `times` in  
   `REPEAT N TIMES DO` from being parsed as multiplication.

---

## Capability Names

The following names are valid after `ALLOW`:

| Capability | Grants |
|------------|--------|
| `file_read` | reading files and directories |
| `file_write` | writing and appending files |
| `file_delete` | deleting files and directories |
| `network` | `fetch` (HTTP) and external calls |
| `exec` | running shell commands |
| `compress` | compress/decompress archives |

---

## Generic Tasks

Generic tasks use type parameters to write polymorphic code:

```esql
define task "identity" [T] with T x returns T as
    return x
end

run task "identity"[number] with 42
run task "identity"[text] with "hello"
```

The compiler monomorphises generic tasks: `identity[number]` and `identity[text]`
become separate specialised task definitions, with mangled names such as
`identity[number]` and `identity[text]`.

---

## String Operations Summary

| Expression | Description | Result type |
|-----------|-------------|-------------|
| `length of expr` | character count | `number` |
| `upper of expr` | to upper-case | `text` |
| `lower of expr` | to lower-case | `text` |
| `concat of a and b` | concatenation | `text` |
| `substr of s from N length M` | substring | `text` |
| `contains of s and needle` | substring test | `bool` (0/1) |
| `split of s by sep` | split to list | `list` |

---

## Reserved Keywords (alphabetical)

`all`, `allow`, `and`, `append`, `as`, `ascending`, `by`, `call`, `cast`,
`catch`, `compress`, `concurrently`, `count`, `create`, `debug`, `define`,
`delete`, `descending`, `directory`, `divided`, `do`, `done`, `each`, `else`,
`end`, `equal`, `every`, `execute`, `expects`, `false`, `fetch`, `file`,
`files`, `float`, `for`, `from`, `get`, `greater`, `group`, `has`, `if`,
`import`, `in`, `into`, `is`, `item`, `join`, `key`, `length`, `less`,
`list`, `lower`, `map`, `module`, `modulo`, `move`, `multiplied`, `network`,
`new`, `not`, `number`, `of`, `off`, `on`, `or`, `parallel`, `plus`, `pop`,
`prepare`, `print`, `push`, `remove`, `repeat`, `return`, `returns`, `rows`,
`run`, `schema`, `set`, `show`, `sorted`, `split`, `substr`, `task`, `text`,
`than`, `then`, `throw`, `times`, `to`, `top`, `true`, `try`, `upper`, `via`,
`version`, `where`, `with`, `write`
