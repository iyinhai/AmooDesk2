import AppKit

// The tile and both links share a coordinate system centred at the icon's
// optical centre. Colours are specified in sRGB (0...255).
typealias Colour = SIMD3<Double>
let size = 1024
let width = 44.0
let white = Colour(255, 255, 255)
func clamp(_ x: Double) -> Double { min(1, max(0, x)) }
func mix(_ a: Colour, _ b: Colour, _ t: Double) -> Colour { a + (b-a) * clamp(t) }
func fade(_ a: Double, _ b: Double, _ x: Double) -> Double {
    let t = clamp((x-a)/(b-a))
    return t*t*(3-2*t)
}
func glow(_ x: Double, _ spread: Double) -> Double {
    let t = x / spread
    return exp(-t*t)
}

// Continuous corners and a satin rolled bevel around the titanium face.
func tileDistance(_ x: Double, _ y: Double) -> Double {
    let a = max(abs(x) - 138, 0) / 274
    let b = max(abs(y) - 138, 0) / 274
    return 274 * (pow(pow(a,2.5) + pow(b,2.5), 0.4) - 1)
}
func titanium(_ x: Double, _ y: Double, _ d: Double) -> Colour {
    let tilt = (y - 0.32*x + 427) / 916
    var face = mix(Colour(9,18,47), Colour(49,88,167), pow(clamp(tilt),1.8))
    face += Colour(24,41,67) * glow(y-393,105) * glow(x+172,380)
    face += Colour(12,27,69) * glow(y+337,105) * glow(x-214,310)
    face -= Colour(4,7,11) * glow(y + 118,244) * glow(x,357)
    let light = clamp(0.45 + 0.0012*y - 0.00063*x)
    let bevel = glow(d+5.2,3.0) * (0.13 + 0.65*light)
    face = mix(face, Colour(208,226,255), bevel)
    face = mix(face, Colour(2,4,11), glow(d+0.7,1.45)*0.68)
    face += Colour(16,17,21) * glow(d+11,8) * (0.3+light)
    return face
}

struct Link {
    var d: Double
    var nx: Double
    var ny: Double
    var phase: Double
    // Distance to the polished centreline and outward surface normal.
    init(_ x: Double, _ y: Double, _ side: Double) {
        let c = 0.882947592858927, s = 0.46947156278589
        let dx = x-side*85, dy = y-side*34
        let u = (dx*c - dy*s)/157
        let v = (dx*s + dy*c)/219
        let r = sqrt(u*u + v*v)
        let gx = u / 157
        let gy = v / 219
        let gl = max(0.00001, sqrt(gx*gx+gy*gy))
        d = (r-1) * r/gl
        nx = (gx*c + gy*s)/gl
        ny = (gy*c - gx*s)/gl
        phase = 0.5 + 0.5 * (0.92*ny - 0.39*nx)
    }

    func silver(_ x: Double, _ y: Double) -> Colour {
        let t = d / width
        let light = ny * 0.88 - nx*0.47
        let bevel = fade(0.72, 1.0, abs(t))
        let ridge = t*(0.19+0.76*bevel)
        let incidence = light*ridge
        let across = (0.86*nx+0.51*ny)
        let sheen = 0.54 * phase + 0.22 - 0.20*t + 0.10*across
        var metal = mix(Colour(106,143,200), Colour(249,252,255), sheen)
        metal += Colour(35,30,26)*glow(across - 0.26*t - 0.65,0.44)
        metal += Colour(36,33,27)*glow(y-x*0.37+180-45*t,88)
        metal += Colour(31,28,22)*glow(y-x*0.39-110-33*t,69)
        metal -= Colour(65,61,51)*glow(across + 0.38*t + 0.86,0.32) * (1-phase)
        metal = mix(metal, Colour(46,76,135), bevel*0.74)
        metal += Colour(100,98,87) * incidence
        metal += Colour(59,57,48)*glow(abs(t)-0.79,0.075)*(0.5 + 0.5*light*t)
        metal = mix(metal, white, glow(abs(t)-0.952,0.048)*(0.68+0.28*light*t))
        return metal
    }
}

func sample(_ x: Double, _ y: Double) -> (Colour,Double) {
    let d = tileDistance(x,y)
    let sh = max(0, tileDistance(x,y+18))
    let alpha = glow(sh,26)*0.26
    if d > 0.6 { return (Colour(0,1,7), alpha) }
    var bg = titanium(x,y,d)
    let a = Link(x,y,-1)
    let b = Link(x,y,1)
    let near = y > 0 ? a : b
    let far = y > 0 ? b : a
    let shadowA = abs(a.d + a.ny*16 - a.nx*3)
    let shadowB = abs(b.d + b.ny*16 - b.nx*3)
    let drop = min(shadowA,shadowB) - width
    bg *= 1 - 0.76*glow(max(0,drop),23)
    let farEdge = abs(far.d)-width
    if farEdge < 1 {
        var silver = far.silver(x,y)
        let rim = max(0, abs(near.d + near.ny*8 - near.nx*3)-width)
        silver = mix(silver, Colour(17,38,87), 0.78 * glow(rim, 32) * fade(0, 38, abs(y)))
        bg = mix(bg, silver, 0.5-farEdge)
    }
    let nearEdge = abs(near.d)-width
    if nearEdge < 1 { bg = mix(bg, near.silver(x,y), 0.5-nearEdge) }
    let mask = clamp(0.5-d)
    return (bg, mask + alpha*(1-mask))
}
let image = NSBitmapImageRep(bitmapDataPlanes:nil, pixelsWide:size, pixelsHigh:size, bitsPerSample:8,
    samplesPerPixel:4, hasAlpha:true, isPlanar:false, colorSpaceName:.deviceRGB,
    bitmapFormat:.alphaNonpremultiplied, bytesPerRow:size*4, bitsPerPixel:32)!
let buffer = image.bitmapData!
for row in 0..<size {
    for col in 0..<size {
        let (rgb, alpha) = sample(Double(col)-511.5, 511.5-Double(row))
        let i = (row*size+col)*4
        buffer[i] = UInt8(clamping:Int(rgb.x.rounded()))
        buffer[i+1] = UInt8(clamping:Int(rgb.y.rounded()))
        buffer[i+2] = UInt8(clamping:Int(rgb.z.rounded()))
        buffer[i+3] = UInt8(clamping:Int((alpha*255).rounded()))
    }
}
try image.representation(using:.png, properties:[:])!.write(to:URL(fileURLWithPath:CommandLine.arguments[1]))
