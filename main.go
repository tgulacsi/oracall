// Cctx, opctx, yright 2017, 2026 Tamás Gulácsi
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unique"

	"golang.org/x/sync/errgroup"

	"github.com/UNO-SOFT/cli"
	"github.com/UNO-SOFT/zlog/v2"
	"github.com/google/renameio/v2"

	custom "github.com/tgulacsi/oracall/custom"
	oracall "github.com/tgulacsi/oracall/lib"
	"github.com/tgulacsi/oracall/lib/objects"
	"github.com/tgulacsi/oracall/source"

	// for Oracle-specific drivers
	"github.com/godror/godror"
)

//go:generate go generate ./lib
// Should install protobuf-compiler to use it, like
// curl -L https://github.com/google/protobuf/releases/download/v3.0.0-beta-2/protoc-3.0.0-beta-2-linux-x86_64.zip -o /tmp/protoc-3.0.0-beta-2-linux-x86_64.zip && unzip -p /tmp/protoc-3.0.0-beta-2-linux-x86_64.zip protoc >$HOME/bin/protoc

var (
	dsn     = os.Getenv("ORACALL_DSN")
	verbose zlog.VerboseVar
	logger  = zlog.NewLogger(zlog.MaybeConsoleHandler(&verbose, os.Stderr)).SLog()

	rReplace = regexp.MustCompile(`\s*=>\s*`)
)

func main() {
	if err := Main(); err != nil {
		logger.Error("ERROR", "error", err)
		os.Exit(1)
	}
}

func Main() error {
	var gopSrc string
	if b, err := exec.Command("go", "env", "GOPATH").Output(); err != nil {
		return fmt.Errorf("go env GOPATH: %w", err)
	} else {
		gopSrc = string(bytes.TrimSpace(b))
	}
	cwd, _ := os.Getwd()

	flags := flag.NewFlagSet("call", flag.ContinueOnError)
	flags.BoolVar(&oracall.SkipMissingTableOf, "skip-missing-table-of", false, "skip functions with missing TableOf info")
	flagDump := flags.String("dump", "", "dump to this csv")
	flagBaseDir := flags.String("base-dir", cwd, "base dir for the -pb-out, -db-out flags")
	flagOut := flags.String("out", "", "dump output to this file, not stdout")
	flagPbOut := flags.String("pb-out", "", "package import path for the Protocol Buffers files, optionally with the package name, like \"my/pb-pkg:main\"")
	flagDbOut := flags.String("db-out", "-:main", "package name of the generated functions, optionally with the package name, like \"my/db-pkg:main\"")
	flags.BoolVar(&custom.ZeroIsAlmostZero, "zero-is-almost-zero", false, "zero should be just almost zero, to distinguish 0 and non-set field")
	flagExcept := flags.String("except", "", "except these functions")
	flagReplace := flags.String("replace", "", "funcA=>funcB")
	flags.IntVar(&oracall.MaxTableSize, "max-table-size", oracall.MaxTableSize, "maximum table size for PL/SQL associative arrays")
	flags.StringVar(&dsn, "connect", dsn, "connect to DB for retrieving function arguments")
	flagPkgCacheDir := flags.String("pkg-cache-dir", "", "directory for per-package JSON cache files")
	flags.BoolVar(&oracall.NumberAsString, "number-as-srtring", false, "all number as string")
	flags.BoolVar(&oracall.NullablePLSInteger, "nullable-pls-integer", false,
		"preserve Oracle NULL versus zero for singular PLS_INTEGER/BINARY_INTEGER")

	var db *sql.DB

	callCmd := cli.Command{Name: "call", Flags: flags,
		FlagConfigs: []cli.FlagConfig{{Name: "out", Short: "o"}},
		Exec: func(ctx context.Context, state *cli.State) error {
			args := state.Args
			if *flagPbOut == "" {
				if *flagDbOut == "" {
					return errors.New("-pb-out or -db-out is required")
				}
				*flagPbOut = *flagDbOut
			} else if *flagDbOut == "" {
				*flagDbOut = *flagPbOut
			}
			pbPath, pbPkg := parsePkgFlag(*flagPbOut)
			dbPath, dbPkg := parsePkgFlag(*flagDbOut)

			// -pb-out may be a plain (relative) path like "testdata/pb" - resolve
			// it to the real filesystem dir (relative to base-dir), then derive
			// the full Go import path from that dir's module (go.mod), so
			// go_package and the generated imports are correct without the user
			// having to spell out the module prefix.
			baseDirAbs, err := filepath.Abs(*flagBaseDir)
			if err != nil {
				return fmt.Errorf("abs %q: %w", *flagBaseDir, err)
			}
			pbImport := pbPath
			if pbPath != "" {
				pbDirFS := pbPath
				if !filepath.IsAbs(pbDirFS) {
					pbDirFS = filepath.Join(baseDirAbs, pbDirFS)
				}
				if imp, ok := importPathFor(pbDirFS, gopSrc); ok {
					pbImport = imp
				}
			}
			logger.Debug("pb-out", "fsPath", pbPath, "importPath", pbImport, "baseDir", baseDirAbs)

			var pattern string
			if len(args) != 0 {
				pattern = args[0]
			}
			if pattern == "" {
				pattern = "%"
			}

			var functions []oracall.Function
			// err is declared above (baseDirAbs derivation).

			filters := [](func(string) bool){func(string) bool { return true }}
			filter := func(s string) bool {
				for _, f := range filters {
					if !f(s) {
						logger.Debug("NOT", "s", s)
						return false
					}
				}
				return true
			}
			if *flagExcept != "" {
				except := strings.FieldsFunc(*flagExcept, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
				logger.Info("found", "except", except)
				filters = append(filters, func(s string) bool {
					for _, e := range except {
						if strings.EqualFold(e, s) {
							return false
						}
					}
					return true
				})
			}

			// var packages map[string]string
			var annotations []oracall.Annotation
			logger.Debug("parse", "db", db != nil, "pkgCacheDir", *flagPkgCacheDir, "pattern", pattern)
			switch {
			case db != nil:
				logger.Info("read from DB")
				_, functions, annotations, err = parseDB(ctx, db, pattern, *flagDump, *flagPkgCacheDir, filter)
			case *flagPkgCacheDir != "":
				logger.Info("read from", "cache", *flagPkgCacheDir)
				// file -> memory: load from per-package cache files, no DB needed.
				if pattern != "%" {
					rPattern := regexp.MustCompile("(?i)" + strings.NewReplacer(
						".", "[.]", "%", ".*",
					).Replace(pattern))
					filters = append(filters, func(s string) bool {
						return rPattern.MatchString(s)
					})
				}
				_, functions, annotations, err = oracall.ParsePackageCaches(ctx, *flagPkgCacheDir, filter)
			default:
				// Legacy: read one big CSV from stdin.
				if pattern != "%" {
					rPattern := regexp.MustCompile("(?i)" + strings.NewReplacer(
						".", "[.]", "%", ".*",
					).Replace(pattern))
					filters = append(filters, func(s string) bool {
						return rPattern.MatchString(s)
					})
				}
				functions, err = oracall.ParseCsvFile("", filter)
			}
			if err != nil {
				return fmt.Errorf("parse: %w", err)
			}

			dbOut, dbOutStdout := os.Stdout, true
			if *flagOut != "" && *flagOut != "-" {
				if dbOut, err = os.Create(*flagOut); err != nil {
					return err
				}
				dbOutStdout = false
			}
			defer dbOut.Close()

			var testOut *os.File
			if dbPath != "" && dbPath != "-" {
				dbFn := "oracall.go"
				if dbPkg != "main" {
					dbFn = dbPkg + ".go"
				}
				dbFn = filepath.Join(*flagBaseDir, dbPath, dbFn)
				logger.Info("Writing generated functions", "file", dbFn)
				// nosemgrep: go.lang.correctness.permissions.file_permission.incorrect-default-permission
				_ = os.MkdirAll(filepath.Dir(dbFn), 0775)
				if dbOutStdout {
					dbOutP, err := renameio.NewPendingFile(dbFn)
					if err != nil {
						return fmt.Errorf("create %s: %w", dbFn, err)
					}
					defer dbOutP.Cleanup()
					dbOut = dbOutP.File
					defer func() {
						if err := dbOutP.CloseAtomicallyReplace(); err != nil {
							logger.Error("close", "file", dbOut.Name(), "error", err)
						}
					}()
				}
				testFn := dbFn[:len(dbFn)-3] + "_test.go"
				testOutP, err := renameio.NewPendingFile(testFn)
				if err != nil {
					return fmt.Errorf("create %s: %w", testFn, err)
				}
				defer testOutP.Cleanup()
				testOut = testOutP.File
				defer func() {
					if err := testOutP.CloseAtomicallyReplace(); err != nil {
						logger.Error("close", "file", testOut.Name(), "error", err)
					}
				}()
			}

			*flagReplace = strings.TrimSpace(*flagReplace)
			for _, elt := range strings.FieldsFunc(
				rReplace.ReplaceAllLiteralString(*flagReplace, "=>"),
				func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
				i := strings.Index(elt, "=>")
				if i < 0 {
					continue
				}
				a := oracall.Annotation{Type: "replace", Name: elt[:i], Other: elt[i+2:]}
				if i = strings.IndexByte(a.Name, '.'); i >= 0 {
					a.Package, a.Name = a.Name[:i], a.Name[i+1:]
					a.Other = strings.TrimPrefix(a.Other, a.Package)
				}
				annotations = append(annotations, a)
			}
			logger.Info("got", "annotations", annotations)
			functions = oracall.ApplyAnnotations(functions, annotations)
			sort.Slice(functions, func(i, j int) bool { return functions[i].Name() < functions[j].Name() })

			grp, grpCtx := errgroup.WithContext(ctx)
			grp.SetLimit(2)
			if dbPath != "" {
				grp.Go(func() error {
					pbImport := pbImport
					if pbPath == dbPath {
						pbImport = ""
					}
					if err := oracall.SaveFunctions(
						ctx,
						dbOut, functions,
						dbPkg, pbImport, false,
					); err != nil {
						return fmt.Errorf("save functions: %w", err)
					}
					return nil
				})
			}
			if testOut != nil {
				grp.Go(func() error {
					pbImport := pbImport
					if pbPath == dbPath {
						pbImport = ""
					}
					if err := oracall.SaveFunctionTests(
						testOut, functions,
						dbPkg, pbImport, false,
					); err != nil {
						return fmt.Errorf("save function tests: %w", err)
					}
					return nil
				})
			}

			if pbPath != "" {
				logger.Debug("SaveProtobuf", "pbPath", pbPath)
				grp.Go(func() error {
					pbFn := "oracall.proto"
					if pbPkg != "main" {
						pbFn = pbPkg + ".proto"
					}
					pbDir := pbPath
					if !filepath.IsAbs(pbDir) {
						pbDir = filepath.Join(baseDirAbs, pbDir)
					}
					pbFn = filepath.Join(pbDir, pbFn)
					// nosemgrep: go.lang.correctness.permissions.file_permission.incorrect-default-permission
					_ = os.MkdirAll(filepath.Dir(pbFn), 0775)
					logger.Info("Writing Protocol Buffers", "file", pbFn)
					fh, err := os.Create(pbFn)
					if err != nil {
						return fmt.Errorf("create proto: %w", err)
					}
					err = oracall.SaveProtobuf(ctx, fh, functions, pbPkg, pbImport)
					if closeErr := fh.Close(); closeErr != nil && err == nil {
						err = closeErr
					}
					if err != nil {
						return fmt.Errorf("SaveProtobuf: %w", err)
					}

					// Generate the Go/gRPC code with buf instead of protoc. The
					// generation template is written next to the .proto; the output
					// lands in <pbDir> — the same place the .proto is, thanks to
					// paths=source_relative — while go_package (pbImport) is the
					// full import path derived from the dir's go.mod. The
					// timestamppb import is redirected to godror/knownpb through
					// the M mapping below, replacing the former sed step.
					genYaml := filepath.Join(pbDir, "buf.gen.yaml")
					logger.Debug("buf", "pbFn", pbFn, "pbDir", pbDir, "genYaml", genYaml, "importPath", pbImport)
					tmpl := "version: v2\n" +
						"plugins:\n" +
						"  - local: protoc-gen-go\n" +
						"    out: " + pbDir + "\n" +
						"    opt:\n" +
						"      - paths=source_relative\n" +
						"      - Mgoogle/protobuf/timestamp.proto=github.com/godror/knownpb/timestamppb\n" +
						"  - local: protoc-gen-go-grpc\n" +
						"    opt:\n" +
						"      - paths=source_relative\n" +
						"    out: " + pbDir + "\n"
					if err := os.WriteFile(genYaml, []byte(tmpl), 0644); err != nil {
						return fmt.Errorf("write %s: %w", genYaml, err)
					}
					// Prefer the buf binary from PATH (works from any module dir);
					// fall back to "go tool buf", which needs buf in the current
					// module's tool directives (i.e. running inside the oracall
					// module itself).
					cmdBuf := "buf"
					args := []string{"generate", "--template", genYaml, pbDir}
					if _, err := exec.LookPath("buf"); err != nil {
						cmdBuf, args = "go", append([]string{"tool", "buf"}, args...)
					}
					cmd := exec.CommandContext(grpCtx, cmdBuf, args...)
					cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
					// cmd.Dir = srcDir
					logger.Info("calling", "buf", cmd.Args)
					if err := cmd.Run(); err != nil {
						return fmt.Errorf("%q: %w", cmd.Args, err)
					}
					return nil
				})
			}

			return grp.Wait()
		},
	}

	flags = flag.NewFlagSet("model", flag.ContinueOnError)
	flagModelOut := flags.String("out", "-", "output file")
	flagModelPkg := flags.String("pkg", "main", "package name to generate - when empty, no package or import is generated")
	genModelCmd := cli.Command{Name: "model", Flags: flags,
		Exec: func(ctx context.Context, state *cli.State) error {
			args := state.Args
			tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				return err
			}
			w := io.WriteCloser(os.Stdout)
			closeOk := w.Close
			if *flagModelOut == "" || *flagModelOut == "-" {
				defer w.Close()
			} else {
				fh, err := renameio.NewPendingFile(*flagModelOut)
				if err != nil {
					return err
				}
				defer fh.Cleanup()
				w = fh
				closeOk = fh.CloseAtomicallyReplace
			}
			if err := generateModel(ctx, w, tx, args, *flagModelPkg); err != nil {
				return err
			}
			return closeOk()
		}, FlagConfigs: []cli.FlagConfig{cli.FlagConfig{Name: "out", Short: "o"}},
	}

	flags = flag.NewFlagSet("update", flag.ContinueOnError)
	flagUpdatePkgCacheDir := flags.String("pkg-cache-dir", "", "directory for per-package JSON cache files (required)")
	updateCmd := cli.Command{Name: "update", Flags: flags,
		Exec: func(ctx context.Context, state *cli.State) error {
			args := state.Args
			if *flagUpdatePkgCacheDir == "" {
				return errors.New("--pkg-cache-dir is required for update")
			}
			if db == nil {
				return errors.New("--connect is required for update")
			}
			pattern := "%"
			if len(args) > 0 {
				pattern = args[0]
			}
			if err := os.MkdirAll(*flagUpdatePkgCacheDir, 0775); err != nil {
				return fmt.Errorf("mkdirAll %s: %w", *flagUpdatePkgCacheDir, err)
			}
			// Connect to DB, write per-package cache files, discard generated functions.
			_, _, _, err := parseDB(ctx, db, pattern, "", *flagUpdatePkgCacheDir, nil)
			return err
		},
	}

	flags = flag.NewFlagSet("objects", flag.ContinueOnError)
	flagObjectsTypes := flags.String("types", "", "types JSON snapshot to read (default: live catalog via -connect)")
	flagObjectsPkg := flags.String("pkg", "", "protobuf/Go package name; for the live catalog also the PL/SQL package to read (required)")
	flagObjectsOut := flags.String("out", "", "output directory for <pkg>.proto and <pkg>_ora.go (required)")
	flagObjectsGoPkg := flags.String("go-package", "", "protobuf go_package import path (default: derived from -out)")
	objectsCmd := cli.Command{Name: "objects", Flags: flags,
		Exec: func(ctx context.Context, state *cli.State) error {
			if *flagObjectsOut == "" {
				return errors.New("-out is required")
			}
			if *flagObjectsPkg == "" {
				return errors.New("-pkg is required")
			}
			var tt *objects.Types
			var names []string
			if *flagObjectsTypes != "" {
				fh, err := os.Open(*flagObjectsTypes)
				if err != nil {
					return fmt.Errorf("open %s: %w", *flagObjectsTypes, err)
				}
				tt = new(objects.Types)
				err = json.UnmarshalRead(fh, tt)
				if closeErr := fh.Close(); err == nil && closeErr != nil {
					err = closeErr
				}
				if err != nil {
					return fmt.Errorf("read %s: %w", *flagObjectsTypes, err)
				}
				names, err = tt.Names(ctx)
				if err != nil {
					return fmt.Errorf("names: %w", err)
				}
			} else {
				if db == nil {
					return errors.New("-connect or -types is required")
				}
				var err error
				if tt, err = objects.NewTypes(ctx, db); err != nil {
					return fmt.Errorf("read types: %w", err)
				}
				names, err = tt.Names(ctx, *flagObjectsPkg)
				if err != nil {
					return fmt.Errorf("names %q: %w", *flagObjectsPkg, err)
				}
			}
			goPackage := *flagObjectsGoPkg
			if goPackage == "" {
				dir, err := filepath.Abs(*flagObjectsOut)
				if err != nil {
					return fmt.Errorf("abs %q: %w", *flagObjectsOut, err)
				}
				if imp, ok := importPathFor(dir, gopSrc); ok {
					goPackage = imp
				}
			}
			protoFn, oraFn, err := objects.WriteFiles(
				ctx, *flagObjectsOut, *flagObjectsPkg, goPackage, tt, names)
			if err != nil {
				return err
			}
			logger.Info("wrote object files",
				"proto", protoFn, "converters", oraFn, "goPackage", goPackage, "types", len(names))
			return nil
		},
	}

	flags = flag.NewFlagSet("oracall", flag.ContinueOnError)
	flags.Var(&verbose, "verbose", "verbose logging")
	flags.StringVar(&dsn, "connect", "", "connect to DB for retrieving function arguments")
	app := cli.Command{Name: "oracall", Flags: flags,
		SubCommands: []*cli.Command{&callCmd, &genModelCmd, &updateCmd, &objectsCmd}, FlagConfigs: []cli.FlagConfig{cli.FlagConfig{Name: "verbose", Short: "v"}},
	}

	if err := cli.Parse(&app, os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			cli.PrintHelp(os.Stderr, &app)
			return nil
		}
		return err
	}

	if dsn != "" {
		P, parseErr := godror.ParseConnString(dsn)
		if parseErr != nil {
			return fmt.Errorf("%s: %w", dsn, parseErr)
		}
		db = sql.OpenDB(godror.NewConnector(P))
		defer db.Close()
		db.SetMaxIdleConns(0)
		if err := db.Ping(); err != nil {
			return fmt.Errorf("ping %s: %w", dsn, err)
		}
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	return cli.Run(ctx, &app, nil)
}

type dbRow struct {
	Package, Object, InOut sql.NullString
	dbType
	SubID    sql.NullInt64
	OID, Seq int
}

func (r dbRow) String() string {
	return fmt.Sprintf("%s.%s %s", r.Package.String, r.Object.String, r.dbType)
}

type dbType struct {
	Argument                        string
	Data, PLS, Owner, Name, Subname string
	Link, Charset, IndexBy          string
	Level                           int
	Prec, Scale, Length             sql.NullInt64
}

func (t dbType) String() string {
	return fmt.Sprintf("%s{%s}[%d](%s[%s]/%s.%s.%s@%s)", t.Argument, t.Data, t.Level, t.PLS, t.IndexBy, t.Owner, t.Name, t.Subname, t.Link)
}

func parseDB(
	ctx context.Context, db *sql.DB, pattern, dumpFn, pkgCacheDir string, filter func(string) bool,
) (
	packages map[string]string, functions []oracall.Function, annotations []oracall.Annotation, err error,
) {
	tbl, objTbl := "user_arguments", "user_objects"
	if strings.HasPrefix(pattern, "DBMS_") || strings.HasPrefix(pattern, "UTL_") {
		tbl, objTbl = "all_arguments", "all_objects"
	}
	tx1, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return packages, functions, annotations, err
	}
	defer tx1.Rollback()

	pat, _, _ := strings.Cut(pattern, ".")
	objTimeQry := `SELECT object_name, last_ddl_time FROM ` + objTbl + ` WHERE object_name LIKE UPPER(:1) AND object_type <> 'PACKAGE BODY'`
	rows, err := tx1.QueryContext(ctx, objTimeQry, pat)
	if err != nil {
		return packages, functions, annotations, fmt.Errorf("%s [%s]: %w", objTimeQry, pattern, err)
	}
	defer rows.Close()
	grp, grpCtx := errgroup.WithContext(ctx)
	grp.SetLimit(4)
	type pkgTimeSubtype struct {
		Time     time.Time
		Subtypes map[string]map[string]string
	}
	pkgs := make(map[string]*pkgTimeSubtype)
	for rows.Next() {
		var nm string
		pts := new(pkgTimeSubtype)
		if err := rows.Scan(&nm, &pts.Time); err != nil {
			return packages, functions, annotations, fmt.Errorf("scan %s [%s]: %w", objTimeQry, pattern, err)
		}
		pkgs[nm] = pts
		grp.Go(func() error {
			sTypes, err := getSubtypes(ctx, db, nm)
			if err != nil {
				return fmt.Errorf("getSubtypes(%s): %w", nm, err)
			}
			// logger.Debug("subtypes", "pkg", nm, "m", sTypes)
			pts.Subtypes = sTypes
			return nil
		})
	}
	if err := grp.Wait(); err != nil {
		return packages, functions, annotations, err
	}

	tx2, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return packages, functions, annotations, err
	}
	defer tx2.Rollback()
	argumentsQry := `` + //nolint:gas
		`SELECT A.*
      FROM
    (SELECT DISTINCT object_id object_id, subprogram_id, sequence*100 seq,
           package_name, object_name,
           data_level, argument_name, in_out,
           data_type, data_precision, data_scale, character_set_name, NULL AS index_by,
           pls_type, char_length, type_owner, type_name, type_subname, type_link
      FROM ` + tbl + `
      WHERE data_type <> 'OBJECT' AND package_name||'.'||object_name LIKE UPPER(:1)
     UNION ALL
     SELECT DISTINCT object_id object_id, subprogram_id, A.sequence*100 + B.attr_no,
            package_name, object_name,
            A.data_level, B.attr_name, A.in_out,
            B.ATTR_TYPE_NAME, B.PRECISION, B.scale, B.character_set_name, NULL AS index_by,
            NVL2(B.ATTR_TYPE_OWNER, B.attr_type_owner||'.', '')||B.attr_type_name, B.length,
			NULL, NULL, NULL, NULL
       FROM all_type_attrs B, ` + tbl + ` A
       WHERE B.owner = A.type_owner AND B.type_name = A.type_name AND
             A.data_type = 'OBJECT' AND
             A.package_name||'.'||A.object_name LIKE UPPER(:2)
     ) A
      ORDER BY 1, 2, 3`

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	dbCh := make(chan dbRow)
	grp, grpCtx = errgroup.WithContext(ctx)
	grp.SetLimit(4)
	grp.Go(func() error {
		defer close(dbCh)
		var collStmt, attrStmt *sql.Stmt
		qry := `SELECT coll_type, elem_type_owner, elem_type_name, elem_type_package,
				   length, precision, scale, character_set_name, index_by,
				   (SELECT MIN(typecode) FROM (
				      SELECT B.typecode FROM all_plsql_types B
				        WHERE B.owner = A.elem_type_owner AND
					          B.type_name = A.elem_type_name AND
						      B.package_name = A.elem_type_package
				      UNION ALL
				      SELECT C.typecode FROM all_types C
				        WHERE C.owner = A.elem_type_owner AND
					          C.type_name = A.elem_type_name
				    )) typecode
			  FROM all_plsql_coll_types A
			  WHERE owner = :owner AND package_name = :pkg AND type_name = :sub
			UNION
			SELECT coll_type, elem_type_owner, elem_type_name, NULL elem_type_package,
				   length, precision, scale, character_set_name, NULL index_by,
				   (SELECT MIN(typecode) FROM all_types B
				      WHERE B.owner = A.elem_type_owner AND
					        B.type_name = A.elem_type_name) typecode
			  FROM all_coll_types A
			  WHERE (owner, type_name) IN (
			    SELECT :owner, :pkg FROM DUAL
				UNION
				SELECT :owner, :sub FROM DUAL
				UNION
				SELECT table_owner, table_name||NVL2(db_link, '@'||db_link, NULL)
				  FROM user_synonyms
				  WHERE synonym_name = :pkg)`
		var resolveTypeShort func(ctx context.Context, typ, owner, name, sub string) ([]dbType, error)
		var err error
		if collStmt, err = tx1.PrepareContext(grpCtx, qry); err != nil {
			logger.Error("ERROR", "qry", qry, "error", err)
		} else {
			defer collStmt.Close()
			if rows, err := collStmt.QueryContext(grpCtx,
				sql.Named("owner", ""), sql.Named("pkg", ""), sql.Named("sub", ""),
			); err != nil {
				collStmt = nil
			} else {
				rows.Close()

				qry = `SELECT attr_name, attr_type_owner, attr_type_name, attr_type_package,
                      length, precision, scale, character_set_name, attr_no,
				      (SELECT MIN(typecode) FROM all_plsql_types B
				         WHERE B.owner = A.attr_type_owner AND B.type_name = A.attr_type_name AND B.package_name = A.attr_type_package) typecode
			     FROM all_plsql_type_attrs A
				 WHERE owner = :owner AND package_name = :pkg AND type_name = :sub
				UNION ALL
				SELECT column_name, data_type_owner, data_type, NULL AS attr_type_package,
                      data_length, data_precision, data_scale, character_set_name, column_id AS attr_no,
                      'PL/SQL RECORD' AS typecode
                 FROM all_tab_cols A
                 WHERE NOT EXISTS (SELECT 1 FROM all_plsql_type_attrs B
                                     WHERE B.owner = :owner AND package_name = :pkg AND type_name = :sub) AND
                       hidden_column = 'NO' AND INSTR(column_name, '$') = 0 AND
                       owner = :owner AND table_name = :pkg
				UNION ALL
				SELECT B.attr_name, B.attr_type_owner, B.attr_type_name, NULL AS attr_type_package,
                       B.length, B.precision, B.scale, B.character_set_name, B.attr_no,
                       (SELECT MIN(typecode) FROM all_types C
                          WHERE C.owner = B.attr_type_owner AND C.type_name = B.attr_type_name) AS typecode
                 FROM all_type_attrs B
                 WHERE B.owner = :owner AND B.type_name = :sub
				 ORDER BY attr_no`
				if attrStmt, err = tx1.PrepareContext(grpCtx, qry); err != nil {
					logger.Error("Prepare", "qry", qry, "error", err)
				} else {
					defer attrStmt.Close()
					if rows, err := attrStmt.QueryContext(grpCtx,
						sql.Named("owner", ""), sql.Named("pkg", ""), sql.Named("sub", ""),
					); err != nil {
						attrStmt = nil
					} else {
						rows.Close()
						resolveTypeShort = func(ctx context.Context, typ, owner, name, sub string) ([]dbType, error) {
							return resolveType(ctx, collStmt, attrStmt, typ, owner, name, sub)
						}
					}
				}
			}
		}

		qry = argumentsQry
		rows, err := tx2.QueryContext(grpCtx,
			qry, pattern, pattern, godror.FetchArraySize(1024), godror.PrefetchCount(1025),
		)
		if err != nil {
			logger.Error("Query", "qry", qry, "error", err)
			return fmt.Errorf("%s: %w", qry, err)
		}
		defer rows.Close()

		var seq int
		for rows.Next() {
			var row dbRow
			if err = rows.Scan(&row.OID, &row.SubID, &row.Seq, &row.Package, &row.Object,
				&row.Level, &row.Argument, &row.InOut,
				&row.Data, &row.Prec, &row.Scale, &row.Charset, &row.IndexBy,
				&row.PLS, &row.Length, &row.Owner, &row.Name, &row.Subname, &row.Link,
			); err != nil {
				return fmt.Errorf("reading row=%v: %w", rows, err)
			}
			row.Seq = seq
			seq++
			select {
			case <-grpCtx.Done():
				return grpCtx.Err()
			case dbCh <- row:
			}
			if resolveTypeShort == nil {
				continue
			}
			if row.Data == "PL/SQL TABLE" || row.Data == "PL/SQL RECORD" || row.Data == "REF CURSOR" || row.Data == "TABLE" {
				plus, err := resolveTypeShort(grpCtx, row.Data, row.Owner, row.Name, row.Subname)
				if err != nil {
					return err
				}
				if plus, err = expandArgs(grpCtx, plus, resolveTypeShort); err != nil {
					return err
				}
				for _, p := range plus {
					row.Seq = seq
					seq++
					row.Argument, row.Data, row.Length, row.Prec, row.Scale, row.Charset, row.IndexBy = p.Argument, p.Data, p.Length, p.Prec, p.Scale, p.Charset, p.IndexBy
					row.Owner, row.Name, row.Subname, row.Link = p.Owner, p.Name, p.Subname, p.Link
					row.Level = p.Level
					select {
					case <-grpCtx.Done():
						return grpCtx.Err()
					case dbCh <- row:
					}
				}
			}
		}
		if err = rows.Close(); err != nil {
			return fmt.Errorf("walking rows: %w", err)
		}
		return nil
	})

	var cwMu sync.Mutex
	var cw *oracall.UACsvWriter
	if dumpFn != "" {
		var fh *os.File
		if fh, err = os.Create(dumpFn); err != nil {
			logger.Error("create", "dump", dumpFn, "error", err)
			return packages, functions, annotations, fmt.Errorf("%s: %w", dumpFn, err)
		}
		if cw, err = oracall.NewUACsvWriter(fh); err != nil {
			return packages, functions, annotations, err
		}
		defer func() {
			cwMu.Lock()
			cw.Flush()
			err := cw.Error()
			if err != nil {
				err = fmt.Errorf("csv flush: %w", err)
			}
			cwMu.Unlock()
			if err != nil {
				logger.Error("flush", "csv", fh.Name(), "error", err)
			}
			if err = fh.Close(); err != nil {
				logger.Error("close", "dump", fh.Name(), "error", err)
			}
		}()
	}

	var prevPackage string
	var docsMu sync.Mutex
	var replMu sync.Mutex
	docs := make(map[string]string)
	// pkgUAs buffers UserArguments per package for cache writing (used when pkgCacheDir != "").
	var pkgUAs map[string]oracall.PackageCache
	if pkgCacheDir != "" {
		pkgUAs = make(map[string]oracall.PackageCache)
	}
	userArgs := make(chan oracall.UserArgument, 16)
	grp.Go(func() error {
		defer close(userArgs)
		ctx := grpCtx
	Loop:
		for {
			var row dbRow
			var ok bool
			select {
			case <-ctx.Done():
				return ctx.Err()
			case row, ok = <-dbCh:
				if !ok {
					break Loop
				}
				if row.Name == "" {
					row.PLS = row.Data
				} else {
					row.PLS = row.Owner + "." + row.Name + "." + row.Subname
					if row.Link != "" {
						row.PLS += "@" + row.Link
					}
				}
			}
			var ua oracall.UserArgument
			ua.DataType = row.Data
			ua.InOut = row.InOut.String
			if !row.Package.Valid {
				continue
			}
			ua.PackageName = row.Package.String
			if ua.PackageName != prevPackage {
				prevPackage = ua.PackageName
				otherDocs := make(map[string]map[string]string)
				if err := func() error {
					buf := bufPool.Get().(*bytes.Buffer)
					defer bufPool.Put(buf)
					buf.Reset()

					logger := logger.With("package", ua.PackageName)
					if srcErr := getSource(ctx, buf, tx1, ua.PackageName); srcErr != nil {
						logger.Error("getSource", "error", srcErr)
						return nil
					}
					replMu.Lock()
					bb := buf.String()
					funDocs, annots, docsErr := source.Parse(ctx, bb)
					otherDocs[ua.PackageName] = funDocs
					if len(annots) != 0 {
						for _, a := range annots {
							if a.Type == "replace_docs" {
								other, nm, _ := strings.Cut(a.Other, ".")
								other = strings.ToUpper(other)
								if _, ok := otherDocs[other]; !ok {
									buf.Reset()
									if srcErr := getSource(ctx, buf, tx1, other); srcErr != nil {
										logger.Error("getSource", "error", srcErr)
									} else if dd, _, err := source.Parse(ctx, bb); err != nil {
										logger.Error("parse", "other", other, "error", err)
									} else {
										otherDocs[other] = dd
									}
								}
								if nm == "" {
									nm = a.Name
								}
								if s := otherDocs[other][nm]; s != "" {
									funDocs[a.Name] = s
								} else {
									logger.Warn("cannot replace_docs", "annotation", a)
								}
								continue
							}
							// logger.Warn("annotation", "a", a)
							a.Package = ua.PackageName
							annotations = append(annotations, a)
						}
					}
					if s := funDocs[""]; s != "" {
						if packages == nil {
							packages = make(map[string]string)
						}
						packages[ua.PackageName] = s
					}
					replMu.Unlock()
					logger.Info("parseDocs", "docs", len(funDocs), "error", docsErr)
					docsMu.Lock()
					pn := oracall.UnoCap(ua.PackageName) + "."
					for nm, doc := range funDocs {
						docs[pn+strings.ToLower(nm)] = doc
					}
					docsMu.Unlock()
					if docsErr == context.DeadlineExceeded {
						docsErr = nil
					}
					return docsErr
				}(); err != nil {
					return err
				}
			}
			pkg, ok := pkgs[ua.PackageName]
			if !ok {
				logger.Warn("no time for", "PackageName", ua.PackageName)
			}
			ua.LastDDL = pkg.Time
			if row.Object.Valid {
				ua.ObjectName = row.Object.String
			}
			if row.Argument != "" {
				ua.ArgumentName = row.Argument
			}
			if row.Charset != "" {
				ua.CharacterSetName = row.Charset
			}
			if row.IndexBy != "" {
				ua.IndexBy = row.IndexBy
			}
			if row.PLS != "" {
				ua.PlsType = row.PLS
			}
			if row.Owner != "" {
				ua.TypeOwner = row.Owner
			}
			if row.Name != "" {
				ua.TypeName = row.Name
			}
			if row.Subname != "" {
				ua.TypeSubname = row.Subname
			}
			if ua.PlsType == "" || ua.PlsType == ua.DataType {
				if t := pkg.Subtypes[ua.ObjectName][ua.ArgumentName]; t != "" {
					ua.PlsType = t
				}
			}
			if row.Link != "" {
				ua.TypeLink = row.Link
			}
			ua.ObjectID = uint(row.OID)
			if row.SubID.Valid {
				ua.SubprogramID = uint(row.SubID.Int64)
			}
			ua.DataLevel = uint8(row.Level)
			ua.Position = uint(row.Seq)
			if row.Prec.Valid {
				ua.DataPrecision = uint8(row.Prec.Int64)
			}
			if row.Scale.Valid {
				ua.DataScale = uint8(row.Scale.Int64)
			}
			if row.Length.Valid {
				ua.CharLength = uint(row.Length.Int64)
			}

			if cw != nil {
				if err = cw.WriteUA(ua); err != nil {
					return err
				}
			}

			userArgs <- ua
			if pkgUAs != nil {
				p, ok := pkgUAs[ua.PackageName]
				if !ok {
					p.Name, p.LastDDL = ua.PackageName, ua.LastDDL
					p.Functions = make(map[string]oracall.FunctionCache)
					pkgUAs[ua.PackageName] = p
				}
				f, ok := p.Functions[ua.ObjectName]
				if !ok {
					f.Name = ua.ObjectName
				}
				f.Arguments = append(f.Arguments, ua)
				p.Functions[ua.ObjectName] = f
			}
		}
		return nil
	})
	filteredArgs := make(chan []oracall.UserArgument, 16)
	grp.Go(func() error { oracall.FilterAndGroup(filteredArgs, userArgs, filter); return nil })
	functions = oracall.ParseArguments(filteredArgs, filter)
	if grpErr := grp.Wait(); grpErr != nil {
		logger.Error("ParseArguments", "error", grpErr)
		return packages, functions, annotations, grpErr
	}

	docNames := make([]string, 0, len(docs))
	for k := range docs {
		docNames = append(docNames, k)
	}
	sort.Strings(docNames)
	var any bool
	for i, f := range functions {
		if f.Documentation == "" {
			if f.Documentation = docs[f.Name()]; f.Documentation == "" {
				any = true
			} else {
				functions[i] = f
			}
		}
	}
	if any {
		logger.Info("any", "has", docNames)
	}
	logger.Info("found", "annotations", annotations)

	// Write per-package cache files if requested.
	if pkgCacheDir != "" && len(pkgUAs) > 0 {
		if err = os.MkdirAll(pkgCacheDir, 0775); err != nil {
			return packages, functions, annotations, fmt.Errorf("mkdirAll %s: %w", pkgCacheDir, err)
		}
		for pkgName, pc := range pkgUAs {
			if packages != nil {
				pc.Documentation = packages[pkgName]
			}
			pn := pkgName + "."
			for k, v := range docs {
				k = strings.ToUpper(k)
				if fn, ok := strings.CutPrefix(k, pn); ok {
					f, ok := pc.Functions[fn]
					if ok {
						f.Documentation = v
						pc.Functions[fn] = f
					} else {
						logger.Warn("no function", "fn", fn)
					}
				} else {
					logger.Warn("no function", "k", k, "prefix", pn)
				}
			}
			for _, a := range annotations {
				if a.Package == pkgName {
					pc.Annotations = append(pc.Annotations, a)
				}
			}
			if err = oracall.WritePackageCache(ctx, pkgCacheDir, pc); err != nil {
				return packages, functions, annotations, fmt.Errorf("WritePackageCache %s: %w", pkgName, err)
			}
		}
	}

	return packages, functions, annotations, nil
}

var bufPool = sync.Pool{New: func() any { return bytes.NewBuffer(make([]byte, 0, 1024)) }}

func getSource(ctx context.Context, w io.Writer, tx *sql.Tx, packageName string) error {
	qry := "SELECT text FROM user_source WHERE name = UPPER(:1) AND type = 'PACKAGE' ORDER BY line"
	rows, err := tx.QueryContext(ctx, qry, packageName, godror.PrefetchCount(129))
	if err != nil {
		return fmt.Errorf("%s [%q]: %w", qry, packageName, err)
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return fmt.Errorf("%s: %w", qry, err)
		}
		line = strings.TrimRight(line, " \t\r\n") + "\n"
		if _, err := io.WriteString(w, line); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%s: %w", qry, err)
	}
	return nil
}

type queryExecer interface {
	godror.Querier
	godror.Execer
}

func getSubtypes(ctx context.Context, tx queryExecer, packageName string) (map[string]map[string]string, error) {
	alterQry := `ALTER PACKAGE ` + packageName + ` COMPILE plscope_settings = 'identifiers:all'`
	if _, err := tx.ExecContext(ctx, alterQry); err != nil {
		return nil, fmt.Errorf("%s: %w", alterQry, err)
	}
	const qry = `SELECT C.name, B.name, A.name
  FROM user_identifiers A
    INNER JOIN user_identifiers B ON B.declared_object_type = A.declared_object_type AND B.object_type = A.object_type AND B.object_name = A.object_name AND B.usage_id = A.usage_context_id
    INNER JOIN user_identifiers C ON C.declared_object_type = A.declared_object_type AND C.object_name = B.object_name AND C.object_type = B.object_type AND C.usage_id = B.usage_context_id
  WHERE C.usage = 'DECLARATION' AND
        B.type IN ('FORMAL IN', 'FORMAL IN OUT', 'FORMAL OUT', 'INFORMAL IN') AND
        B.usage = 'DECLARATION' AND
        A.declared_object_type = 'PACKAGE' AND
        A.object_name = :1 AND
        A.type = 'SUBTYPE' AND A.USAGE = 'REFERENCE'`
	rows, err := tx.QueryContext(ctx, qry, packageName)
	if err != nil {
		return nil, fmt.Errorf("%s [%s]: %w", qry, packageName, err)
	}
	defer rows.Close()
	sTypes := make(map[string]map[string]string)
	for rows.Next() {
		var prc, attr, typ string
		if err = rows.Scan(&prc, &attr, &typ); err != nil {
			return sTypes, fmt.Errorf("scan %s: %w", qry, err)
		}
		// logger.Debug("getSubtypes", "prc", prc, "attr", attr, "typ", typ)
		m := sTypes[prc]
		if m == nil {
			m = make(map[string]string)
		}
		m[attr] = unique.Make(typ).Value()
		sTypes[prc] = m
	}
	return sTypes, rows.Err()
}

func parsePkgFlag(s string) (string, string) {
	if s == "" {
		return "", ""
	}
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		return s[:i], s[i+1:]
	}
	pkg := path.Base(s)
	if pkg == "" {
		pkg = "main"
	}
	return s, pkg
}

// importPathFor returns the Go import path of dir, derived from the go.mod
// found in dir or one of its parents (module path + relative dir). If no
// go.mod is found up to the filesystem root, it falls back to a GOPATH/src
// relative path (gopSrc is the output of "go env GOPATH"), and returns ok=false
// when even that fails — the caller should then use the raw path as-is.
func importPathFor(dir, gopSrc string) (string, bool) {
	dir = filepath.Clean(dir)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", false
	}
	for d := dir; ; d = filepath.Dir(d) {
		if b, err := os.ReadFile(filepath.Join(d, "go.mod")); err == nil {
			if mod := moduleLine(b); mod != "" {
				rel, err := filepath.Rel(d, dir)
				if err != nil {
					return mod, true
				}
				return path.Join(mod, filepath.ToSlash(rel)), true
			}
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
	}
	// GOPATH fallback: dir under $GOPATH/src => import path is the path
	// relative to $GOPATH/src.
	for _, gopath := range filepath.SplitList(gopSrc) {
		src := filepath.Join(gopath, "src")
		if rel, err := filepath.Rel(src, dir); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel), true
		}
	}
	return "", false
}

// moduleLine extracts the "module X" directive from go.mod contents.
func moduleLine(b []byte) string {
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "module"); ok {
			return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "//"))
		}
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "(") {
			continue
		}
		// anything before the module line (only comments expected) - keep looking
	}
	return ""
}

func resolveType(ctx context.Context, collStmt, attrStmt *sql.Stmt, typ, owner, pkg, sub string) ([]dbType, error) {
	plus := make([]dbType, 0, 4)
	var rows *sql.Rows
	var err error

	switch typ {
	case "PL/SQL TABLE", "PL/SQL INDEX TABLE", "TABLE":
		/*SELECT coll_type, elem_type_owner, elem_type_name, elem_type_package,
			   length, precision, scale, character_set_name, index_by
		  FROM all_plsql_coll_types
		  WHERE owner = :1 AND package_name = :2 AND type_name = :3*/
		if rows, err = collStmt.QueryContext(ctx,
			sql.Named("owner", owner), sql.Named("pkg", pkg), sql.Named("sub", sub),
		); err != nil {
			return plus, err
		}
		defer rows.Close()
		for rows.Next() {
			var t dbType
			var typeCode string
			if err = rows.Scan(&t.Data, &t.Owner, &t.Subname, &t.Name,
				&t.Length, &t.Prec, &t.Scale, &t.Charset, &t.IndexBy, &typeCode,
			); err != nil {
				return plus, fmt.Errorf("%v: %w", collStmt, err)
			}
			if typeCode != "COLLECTION" {
				t.Data = typeCode
			}
			if t.Data == "" {
				t.Data = t.Subname
			}
			if t.Data == "PL/SQL INDEX TABLE" {
				t.Data = "PL/SQL TABLE"
			}
			t.Level = 1
			plus = append(plus, t)
		}

	case "REF CURSOR":
		/*
			ARGUMENT_NAME	SEQUENCE	DATA_LEVEL	DATA_TYPE
			        	1	0	REF CURSOR
			        	2	1	PL/SQL RECORD
			SZERZ_AZON	3	2	NUMBER
			UZENET_TIP	4	2	CHAR
			HIBAKOD  	5	2	VARCHAR2
			DATUM   	6	2	DATE
			UTOLSO_TIP	7	2	CHAR
			JAVITVA  	8	2	VARCHAR2
			P_IDO_TOL	9	0	DATE
			P_IDO_IG	10	0	DATE
		*/
		plus = append(plus, dbType{Owner: owner, Name: pkg, Subname: sub, Data: "PL/SQL RECORD", Level: 1})

	case "PL/SQL RECORD", "OBJECT":
		/*SELECT attr_name, attr_type_owner, attr_type_name, attr_type_package,
		                      length, precision, scale, character_set_name, attr_no
					     FROM all_plsql_type_attrs
						 WHERE owner = :1 AND package_name = :2 AND type_name = :3
						 ORDER BY attr_no

		An OBJECT (a schema-level SQL type) has no package: its attributes are
		in all_type_attrs, which the attrStmt's third branch covers, keyed by
		(owner, sub) since pkg is empty for schema-level types.*/
		if rows, err = attrStmt.QueryContext(ctx,
			sql.Named("owner", owner), sql.Named("pkg", pkg), sql.Named("sub", sub),
		); err != nil {
			return plus, err
		}
		defer rows.Close()
		for rows.Next() {
			var t dbType
			var attrNo sql.NullInt64
			var typeCode string
			if err = rows.Scan(&t.Argument, &t.Owner, &t.Subname, &t.Name,
				&t.Length, &t.Prec, &t.Scale, &t.Charset, &attrNo, &typeCode,
			); err != nil {
				return plus, fmt.Errorf("%v: %w", attrStmt, err)
			}
			t.Data = typeCode
			if typeCode == "COLLECTION" {
				t.Data = "PL/SQL TABLE"
			}
			if t.Owner == "" && t.Subname != "" {
				t.Data = t.Subname
			}
			if t.Data == "PL/SQL INDEX TABLE" {
				t.Data = "PL/SQL TABLE"
			}
			t.Level = 1
			plus = append(plus, t)
		}
	default:
		return nil, fmt.Errorf("%s: %w", typ, errors.New("unknown type"))
	}
	if rows != nil {
		err = rows.Err()
	}
	if len(plus) == 0 && err == nil {
		err = fmt.Errorf("%s/%s.%s.%s: %w", typ, owner, pkg, sub, errors.New("not found"))
	}
	return plus, err
}

// SUBPROGRAM_ID	ARGUMENT_NAME	SEQUENCE	DATA_LEVEL	DATA_TYPE	IN_OUT
//	P_KARSZAM   	1	0	NUMBER	IN
//	P_TSZAM	        2	0	NUMBER	IN
//	P_OUTPUT    	3	0	PL/SQL TABLE	OUT
//           		4	1	PL/SQL RECORD	OUT
//	F_SZERZ_AZON	5	2	NUMBER	OUT

/*
ARGUMENT_NAME	SEQUENCE	DATA_LEVEL	DATA_TYPE	TYPE_OWNER	TYPE_NAME	TYPE_SUBNAME
P_SZERZ_AZON	1	0	NUMBER
P_OUTPUT    	2	0	PL/SQL TABLE	ABLAK	DB_SPOOLSYS3	TYPE_OUTLIST_078
	            3	1	PL/SQL RECORD	ABLAK	DB_SPOOLSYS3	TYPE_OUTPUT_078
TRANZ_KEZDETE	4	2	DATE
TRANZ_VEGE    	5	2	DATE
KOLTSEG	        6	2	NUMBER
ERTE..TT_ALAPOK	7	2	PL/SQL TABLE	ABLAK	DB_SPOOLSYS3	ATYPE_OUTLIST_UNIT
             	8	3	PL/SQL RECORD	ABLAK	DB_SPOOLSYS3	ATYPE_OUTPUT_UNIT
F_UNIT_RNEV  	9	4	VARCHAR2
F_UNIT_NEV  	10	4	VARCHAR2
F_ISIN       	11	4	VARCHAR2
UNIT_DB	        12	4	NUMBER
UNIT_ARF	    13	4	NUMBER
VASAROLT_ALAPOK	14	2	PL/SQL TABLE	ABLAK	DB_SPOOLSYS3	ATYPE_OUTLIST_UNIT
	            15	3	PL/SQL RECORD	ABLAK	DB_SPOOLSYS3	ATYPE_OUTPUT_UNIT
F_UNIT_RNEV	    16	4	VARCHAR2
F_UNIT_NEV    	17	4	VARCHAR2
F_ISIN        	18	4	VARCHAR2
UNIT_DB       	19	4	NUMBER
UNIT_ARF     	20	4	NUMBER
*/

func expandArgs(ctx context.Context, plus []dbType, resolveTypeShort func(ctx context.Context, typ, owner, name, sub string) ([]dbType, error)) ([]dbType, error) {
	for i := 0; i < len(plus); i++ {
		p := plus[i]
		if p.Data == "PL/SQL INDEX TABLE" {
			p.Data = "PL/SQL TABLE"
		}
		// An OBJECT row expands into its all_type_attrs attributes only when
		// it is an (unnamed) collection element: the named OBJECT attributes
		// of a top-level OBJECT argument are already emitted by the
		// argumentsQry's all_type_attrs union branch.
		if p.Data == "TABLE" || p.Data == "PL/SQL TABLE" || p.Data == "PL/SQL RECORD" || p.Data == "REF CURSOR" ||
			p.Data == "OBJECT" && p.Argument == "" {
			q, err := resolveTypeShort(ctx, p.Data, p.Owner, p.Name, p.Subname)
			if err != nil {
				return plus, fmt.Errorf("%+v: %w", p, err)
			}
			for i, x := range q {
				if x.Data == "PL/SQL INDEX TABLE" {
					x.Data = "PL/SQL TABLE"
				}
				x.Level += p.Level
				q[i] = x
			}
			plus = append(plus[:i+1], append(q, plus[i+1:]...)...)
		}
	}
	return plus, nil
}

// vim: set fileencoding=utf-8 noet:
