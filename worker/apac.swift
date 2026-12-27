// Optional macOS helper. AVAssetReader applies the movie's timing edits and
// downmixes Apple Spatial Audio, including the separate dialogue channel.
import AVFoundation
import Foundation

func decode(_ url: URL, startMS: Int64, endMS: Int64?) async throws {
    let asset = AVURLAsset(url: url, options: [
        AVURLAssetReferenceRestrictionsKey: AVAssetReferenceRestrictions.forbidAll.rawValue,
        AVURLAssetPreferPreciseDurationAndTimingKey: true
    ])
    guard let track = try await asset.loadTracks(withMediaType: .audio).first,
          let format = try await track.load(.formatDescriptions).first,
          CMFormatDescriptionGetMediaSubType(format) == kAudioFormatAPAC else { exit(1) }

    let reader = try AVAssetReader(asset: asset)
    let output = AVAssetReaderTrackOutput(track: track, outputSettings: [
        AVFormatIDKey: kAudioFormatLinearPCM, AVSampleRateKey: 48000, AVNumberOfChannelsKey: 2,
        AVLinearPCMBitDepthKey: 16, AVLinearPCMIsFloatKey: false,
        AVLinearPCMIsBigEndianKey: false, AVLinearPCMIsNonInterleaved: false
    ])
    guard reader.canAdd(output) else { exit(1) }
    reader.add(output)
    let start = CMTime(value: startMS, timescale: 1000)
    let end = endMS.map { CMTime(value: $0, timescale: 1000) } ?? .positiveInfinity
    reader.timeRange = CMTimeRange(start: start, end: end)
    guard reader.startReading() else { exit(1) }

    let pipe = FileHandle.standardOutput
    var started = false
    while let sample = output.copyNextSampleBuffer() {
        guard let block = CMSampleBufferGetDataBuffer(sample) else { exit(1) }
        let length = CMBlockBufferGetDataLength(block)
        if length == 0 { continue }
        var data = Data(count: length)
        let status = data.withUnsafeMutableBytes { bytes in
            CMBlockBufferCopyDataBytes(block, atOffset: 0, dataLength: length,
                                       destination: bytes.baseAddress!)
        }
        guard status == kCMBlockBufferNoErr else { exit(1) }
        if !started {
            // Let the worker fall back to AAC if initialization or the first read failed.
            try pipe.write(contentsOf: Data([1]))
            started = true
        }
        try pipe.write(contentsOf: data)
    }
    guard started, reader.status == .completed else { exit(1) }
}

let args = CommandLine.arguments
guard args.count == 4, let start = Int64(args[2]), start >= 0 else { exit(1) }
let end = Int64(args[3])
guard args[3] == "-" || (end ?? 0) > start else { exit(1) }
do {
    try await decode(URL(fileURLWithPath: args[1]), startMS: start, endMS: end)
} catch {
    exit(1)
}
