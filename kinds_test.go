package onearchive_test

import (
	"fmt"
	"testing"

	"recursiveai.org/go/onearchive"
	"recursiveai.org/go/onearchive/brotli"
	"recursiveai.org/go/onearchive/brotli/brotlicore"
	"recursiveai.org/go/onearchive/cab"
	"recursiveai.org/go/onearchive/cfb"
	"recursiveai.org/go/onearchive/cpio"
	"recursiveai.org/go/onearchive/flate/flatecore"
	"recursiveai.org/go/onearchive/iso9660"
	"recursiveai.org/go/onearchive/lzma"
	"recursiveai.org/go/onearchive/lzma/lzmacore"
	"recursiveai.org/go/onearchive/ppmd"
	"recursiveai.org/go/onearchive/rar"
	"recursiveai.org/go/onearchive/sevenzip"
	"recursiveai.org/go/onearchive/tar"
	"recursiveai.org/go/onearchive/zip"
	"recursiveai.org/go/onearchive/zstd"
	"recursiveai.org/go/onearchive/zstd/zstdcore"
)

// Every kind and enumeration has a name, and "unknown" for other values.
func TestKindStrings(t *testing.T) {
	for _, c := range []struct {
		value fmt.Stringer
		want  string
	}{
		{brotli.ModeGeneric, "generic"},
		{brotli.ModeFont, "font"},
		{brotli.Mode(200), "unknown"},
		{brotlicore.Identity, "identity"},
		{brotlicore.OmitLast, "omit last"},
		{brotlicore.TransformKind(200), "unknown"},
		{cab.NotContinued, "none"},
		{cab.FromPreviousToNext, "from previous to next"},
		{cab.Continuation(200), "unknown"},
		{cfb.ColorRed, "red"},
		{cfb.ColorBlack, "black"},
		{cfb.Color(200), "unknown"},
		{cpio.TypeReg, "file"},
		{cpio.TypeLink, "hardlink"},
		{cpio.Type(200), "unknown"},
		{iso9660.TypeReg, "file"},
		{iso9660.TypeLink, "hardlink"},
		{iso9660.Type(200), "unknown"},
		{flatecore.LiteralLengthAlphabet, "literal/length"},
		{flatecore.CodeLengthAlphabet, "code length"},
		{flatecore.Alphabet(200), "unknown"},
		{flatecore.Invalid, "invalid"},
		{flatecore.CodeLength, "code length"},
		{flatecore.SymbolKind(200), "unknown"},
		{flatecore.Auto, "auto"},
		{flatecore.FixedOrStored, "fixed or stored"},
		{flatecore.BlockKind(200), "unknown"},
		{lzmacore.HC3, "HC3"},
		{lzmacore.BT4, "BT4"},
		{lzmacore.MatchFinder(200), "unknown"},
		{lzma.ModeFast, "fast"},
		{lzma.ModeNormal, "normal"},
		{lzma.Mode(200), "unknown"},
		{lzma.HashChain3, "HC3"},
		{lzma.BinaryTree4, "BT4"},
		{lzma.MatchFinder(200), "unknown"},
		{onearchive.DamagedKeep, "keep"},
		{onearchive.DamagedFail, "fail"},
		{onearchive.DamagedPolicy(200), "unknown"},
		{onearchive.LinkSafe, "safe"},
		{onearchive.LinkUnsafe, "unsafe"},
		{onearchive.LinkPolicy(200), "unknown"},
		{onearchive.ExistingRefuse, "refuse"},
		{onearchive.ExistingOverwrite, "overwrite"},
		{onearchive.ExistingPolicy(200), "unknown"},
		{ppmd.Restart, "restart"},
		{ppmd.CutOff, "cut off"},
		{ppmd.RestoreMethod(200), "unknown"},
		{rar.Windows, "Windows"},
		{rar.Unix, "Unix"},
		{rar.HostOS(200), "unknown"},
		{rar.NoRedirection, "none"},
		{rar.FileCopy, "file copy"},
		{rar.RedirectionType(200), "unknown"},
		{rar.CompressedEntry, "compressed entry"},
		{rar.RAR4Archive, "RAR 4 archive"},
		{rar.UnsupportedKind(200), "unknown"},
		{sevenzip.FilterAuto, "auto"},
		{sevenzip.FilterRISCV, "RISC-V"},
		{sevenzip.Filter(200), "unknown"},
		{tar.TypeReg, "file"},
		{tar.TypeGNUSparse, "GNU sparse file"},
		{tar.Type(200), "unknown"},
		{zip.NoEncryption, "none"},
		{zip.OtherEncryption, "other"},
		{zip.Encryption(200), "unknown"},
		{zip.DirectoryUnusable, "directory"},
		{zip.SkippedBytes, "skipped bytes"},
		{zip.DamagedEntry, "entry"},
		{zip.Truncated, "truncated"},
		{zip.SearchCut, "search cut short"},
		{zip.DamageKind(200), "unknown"},
		{zip.Zip64Auto, "auto"},
		{zip.Zip64Never, "never"},
		{zip.Zip64Mode(200), "unknown"},
		{zip.DescriptorAuto, "auto"},
		{zip.DescriptorNever, "never"},
		{zip.DescriptorMode(200), "unknown"},
		{zstd.FastCover, "fastcover"},
		{zstd.Cover, "cover"},
		{zstd.TrainAlgorithm(200), "unknown"},
		{zstd.ScoreSquareRoot, "square root"},
		{zstd.ScoreFrequency, "frequency"},
		{zstd.SegmentScore(200), "unknown"},
		{zstdcore.LiteralsLengthAlphabet, "literals length"},
		{zstdcore.MatchLengthAlphabet, "match length"},
		{zstdcore.Alphabet(200), "unknown"},
		{zstdcore.RawBlock, "raw"},
		{zstdcore.CompressedBlock, "compressed"},
		{zstdcore.BlockKind(200), "unknown"},
	} {
		if got := c.value.String(); got != c.want {
			t.Errorf("%T(%d): %q, want %q", c.value, c.value, got, c.want)
		}
	}
}
