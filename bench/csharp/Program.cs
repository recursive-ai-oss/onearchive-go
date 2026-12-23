// Times one row of the benchmarks with the published C# packages. The Go harness
// starts one process per row and drives it over standard input, one command per
// line, with tab-separated fields:
//
//	warm <input> <size> <output>  run on a small input until the JIT has settled
//	run <input> <size>            time one operation
//	save <output>                 write the result of the last run
//
// The answers are "ok", for run "ok <ns> <outbytes> <allocated bytes>", or
// "error <message>". An input of members has their lengths and names in
// <input>.files. <size> is the uncompressed length, for decompression.
using System.Buffers;
using System.Buffers.Binary;
using System.Diagnostics;
using RecursiveAI.OneArchive;
using RecursiveAI.OneArchive.SevenZip;
using RecursiveAI.OneCompress.Deflate64;
using RecursiveAI.OneCompress.Lzx;
using RecursiveAI.OneCompress.Ppmd;
using RecursiveAI.OneCompress.Zstd;

var options = new Dictionary<string, string>();
foreach (string arg in args.Skip(1))
{
    string[] kv = arg.Split('=', 2);
    options[kv[0]] = kv[1];
}

int Number(string name) => int.Parse(options[name]);

try
{
    if (args[0] == "version")
    {
        string package = typeof(Deflate64Encoder).Assembly.GetName().Version!.ToString(3);
        Console.WriteLine($"RecursiveAI.OneCompress and RecursiveAI.OneArchive {package} on .NET {Environment.Version}");
        return 0;
    }

    Op op = Make(args[0]);
    var inputs = new Dictionary<string, Input>();
    var memory = new MemoryStream();
    var count = new Count();
    Input? last = null;

    Input Load(string path, string size)
    {
        if (!inputs.TryGetValue(path, out Input? input))
        {
            input = Input.Read(path, int.Parse(size));
            inputs[path] = input;
        }

        return input;
    }

    // Encoders write to memory that is kept; decoders are timed writing to a
    // sink that only counts, as the Go rows are.
    Stream Once(Input input)
    {
        if (op.Decodes)
        {
            count.Total = 0;
            op.Run(input, count);
            if (count.Total != input.Size)
            {
                throw new InvalidDataException($"{count.Total} bytes of output, want {input.Size}");
            }

            return count;
        }

        memory.SetLength(0);
        op.Run(input, memory);
        return memory;
    }

    void Save(Input input, string path)
    {
        using var file = File.Create(path);
        if (op.Decodes)
        {
            op.Run(input, file);
        }
        else
        {
            file.Write(memory.GetBuffer(), 0, (int)memory.Length);
        }
    }

    while (Console.ReadLine() is { } line)
    {
        string[] command = line.Split('\t');
        switch (command[0])
        {
            case "warm":
                last = Load(command[1], command[2]);
                // Tiered compilation recompiles a method after 30 calls and a
                // short pause, in the background.
                var warm = Stopwatch.StartNew();
                for (int i = 0; (i < 40 || warm.ElapsedMilliseconds < 1000) && (i < 2 || warm.ElapsedMilliseconds < 8000); i++)
                {
                    Once(last);
                }

                Thread.Sleep(300);
                for (int i = 0; i < 2; i++)
                {
                    Once(last);
                }

                Save(last, command[3]);
                Console.WriteLine("ok");
                break;
            case "run":
                last = Load(command[1], command[2]);
                if (!op.Decodes && memory.Capacity < last.Size + last.Size / 8 + (1 << 16))
                {
                    memory.SetLength(0);
                    memory.Capacity = last.Size + last.Size / 8 + (1 << 16);
                }

                GC.Collect();
                long allocated = GC.GetTotalAllocatedBytes(true);
                long start = Stopwatch.GetTimestamp();
                Stream sink = Once(last);
                TimeSpan elapsed = Stopwatch.GetElapsedTime(start);
                allocated = GC.GetTotalAllocatedBytes(true) - allocated;
                long outbytes = op.Decodes ? last.Data.Length : sink.Length;
                Console.WriteLine($"ok\t{elapsed.Ticks * 100}\t{outbytes}\t{allocated}");
                break;
            case "save":
                Save(last!, command[1]);
                Console.WriteLine("ok");
                break;
            default:
                throw new InvalidDataException("unknown command " + command[0]);
        }
    }

    return 0;
}
catch (Exception e)
{
    Console.WriteLine("error\t" + $"{e.GetType().Name}: {e.Message}".ReplaceLineEndings(" "));
    return 1;
}

Op Make(string kind)
{
    switch (kind)
    {
        case "deflate64-compress":
        {
            var encoder = new Deflate64Encoder(new Deflate64Options { Level = Number("level") });
            byte[] buffer = [];
            return new Op(false, (input, sink) =>
            {
                Grow(ref buffer, input.Data.Length);
                encoder.Reset();
                OperationStatus status = encoder.Compress(input.Data, buffer, out int consumed, out int written, true);
                Done(status, consumed, input);
                sink.Write(buffer, 0, written);
            });
        }

        case "ppmdh-compress":
        {
            var settings = new PpmdHOptions { Order = Number("order"), MemorySize = Number("memory"), WriteEndMarker = false };
            byte[] buffer = [];
            return new Op(false, (input, sink) =>
            {
                Grow(ref buffer, input.Data.Length);
                var encoder = new PpmdHEncoder(settings);
                OperationStatus status = encoder.Compress(input.Data, buffer, out int consumed, out int written, true);
                Done(status, consumed, input);
                sink.Write(buffer, 0, written);
            });
        }

        case "ppmdi-compress":
        {
            var settings = new PpmdIOptions
            {
                Order = Number("order"),
                MemorySize = Number("memory"),
                RestoreMethod = (PpmdRestoreMethod)Number("restore"),
                WriteEndMarker = true,
            };
            byte[] buffer = [];
            return new Op(false, (input, sink) =>
            {
                Grow(ref buffer, input.Data.Length);
                var encoder = new PpmdIEncoder(settings);
                OperationStatus status = encoder.Compress(input.Data, buffer, out int consumed, out int written, true);
                Done(status, consumed, input);
                sink.Write(buffer, 0, written);
            });
        }

        case "ppmdh-decompress":
        {
            byte[] chunk = new byte[64 << 10];
            return new Op(true, (input, sink) =>
            {
                var decoder = new PpmdHDecoder(new PpmdHDecompressionOptions
                {
                    Order = Number("order"),
                    MemorySize = Number("memory"),
                    OutputSize = input.Size,
                });
                Drain(input, sink, chunk, (source, destination) =>
                {
                    OperationStatus status = decoder.Decompress(source, destination, out int consumed, out int written, true);
                    return (status, consumed, written);
                });
            });
        }

        case "ppmdi-decompress":
        {
            byte[] chunk = new byte[64 << 10];
            return new Op(true, (input, sink) =>
            {
                var decoder = new PpmdIDecoder(new PpmdIDecompressionOptions
                {
                    Order = Number("order"),
                    MemorySize = Number("memory"),
                    RestoreMethod = (PpmdRestoreMethod)Number("restore"),
                    OutputSize = input.Size,
                });
                Drain(input, sink, chunk, (source, destination) =>
                {
                    OperationStatus status = decoder.Decompress(source, destination, out int consumed, out int written, true);
                    return (status, consumed, written);
                });
            });
        }

        case "lzx-decompress":
        {
            // The input is the stream, the compressed size of each frame (16
            // bits) and their number (32 bits). The decoder is given the frames
            // one by one, as a cabinet holds them.
            var decoder = new LzxDecoder(Number("window"), new LzxDecompressionOptions());
            byte[] output = [];
            return new Op(true, (input, sink) =>
            {
                if (output.Length < input.Size)
                {
                    output = new byte[input.Size];
                }

                ReadOnlySpan<byte> data = input.Data;
                int frames = BinaryPrimitives.ReadInt32LittleEndian(data[^4..]);
                ReadOnlySpan<byte> sizes = data[^(4 + 2 * frames)..^4];
                decoder.Reset();
                int at = 0, done = 0;
                for (int i = 0; i < frames && done < input.Size; i++)
                {
                    int compressed = BinaryPrimitives.ReadUInt16LittleEndian(sizes[(2 * i)..]);
                    int length = Math.Min(input.Size - done, LzxDecoder.FrameSize);
                    decoder.DecodeFrame(data.Slice(at, compressed), output.AsSpan(done, length), out _);
                    at += compressed;
                    done += length;
                }

                sink.Write(output, 0, done);
            });
        }

        case "7z-write":
        {
            // Every setting that the Go writer has a default for is given here,
            // so that the two sides write the same kind of archive.
            var settings = new SevenZipWriterOptions
            {
                Method = SevenZipMethod.Lzma2,
                Level = Number("level"),
                Solid = true,
                SolidBlockSize = long.Parse(options["block"]),
                Filter = SevenZipFilter.Auto,
                EncodeHeader = true,
            };
            return new Op(false, (input, sink) =>
            {
                using var writer = new SevenZipWriter(sink, settings, leaveOpen: true);
                foreach ((string name, int offset, int length) in input.Files)
                {
                    writer.WriteEntry(new ArchiveEntry { Name = name, Size = length }, input.Data.AsMemory(offset, length));
                }

                writer.Finish();
            });
        }

        case "zstd-train":
        {
            int record = Number("record");
            var settings = new ZstdDictionaryTrainingOptions
            {
                DictionarySize = Number("size"),
                Optimize = options["optimize"] == "true",
                SegmentSize = 256,
                DmerSize = 8,
                MaxDegreeOfParallelism = 1,
            };
            return new Op(false, (input, sink) =>
            {
                var samples = new List<ReadOnlyMemory<byte>>(input.Data.Length / record);
                for (int at = 0; at + record <= input.Data.Length; at += record)
                {
                    samples.Add(input.Data.AsMemory(at, record));
                }

                sink.Write(ZstdDictionary.Train(samples, settings));
            });
        }

        default:
            throw new InvalidDataException("unknown row " + kind);
    }
}

static void Grow(ref byte[] buffer, int input)
{
    int need = input + input / 8 + (1 << 16);
    if (buffer.Length < need)
    {
        buffer = new byte[need];
    }
}

static void Done(OperationStatus status, int consumed, Input input)
{
    if (status != OperationStatus.Done || consumed != input.Data.Length)
    {
        throw new InvalidDataException($"the encoder stopped at {consumed} of {input.Data.Length} bytes: {status}");
    }
}

static void Drain(Input input, Stream sink, byte[] chunk, Step step)
{
    int at = 0;
    long total = 0;
    while (total < input.Size)
    {
        (OperationStatus status, int consumed, int written) = step(input.Data.AsSpan(at), chunk);
        at += consumed;
        total += written;
        sink.Write(chunk, 0, written);
        if (status == OperationStatus.Done)
        {
            break;
        }

        if (written == 0 && consumed == 0)
        {
            throw new InvalidDataException("the decoder stopped: " + status);
        }
    }
}

internal delegate (OperationStatus Status, int Consumed, int Written) Step(ReadOnlySpan<byte> source, Span<byte> destination);

internal sealed record Op(bool Decodes, Action<Input, Stream> Run);

internal sealed record Input(byte[] Data, int Size, List<(string Name, int Offset, int Length)> Files)
{
    public static Input Read(string path, int size)
    {
        var files = new List<(string, int, int)>();
        if (File.Exists(path + ".files"))
        {
            int offset = 0;
            foreach (string line in File.ReadLines(path + ".files"))
            {
                string[] member = line.Split(' ', 2);
                int length = int.Parse(member[0]);
                files.Add((member[1], offset, length));
                offset += length;
            }
        }

        return new Input(File.ReadAllBytes(path), size, files);
    }
}

internal sealed class Count : Stream
{
    public long Total;

    public override bool CanRead => false;
    public override bool CanSeek => false;
    public override bool CanWrite => true;
    public override long Length => Total;
    public override long Position { get => Total; set => throw new NotSupportedException(); }
    public override void Flush() { }
    public override int Read(byte[] buffer, int offset, int count) => throw new NotSupportedException();
    public override long Seek(long offset, SeekOrigin origin) => throw new NotSupportedException();
    public override void SetLength(long value) => throw new NotSupportedException();
    public override void Write(byte[] buffer, int offset, int count) => Total += count;
    public override void Write(ReadOnlySpan<byte> buffer) => Total += buffer.Length;
}
