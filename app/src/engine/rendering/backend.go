package rendering

import (
	"gofront/dom"
	"gofront/webgpu"

	"js:./interop.d.ts"
)

// Capabilities reports adapter limits the renderer cares about.
type Capabilities struct {
	MaxTextureSize int
	MaxAnisotropy  int
}

// Backend owns the WebGPU device, the swapchain canvas and the shared
// default resources. Render passes and pipelines live in Renderer; Backend
// is the thin device layer every resource is created through.
type Backend struct {
	Canvas       dom.HTMLCanvasElement
	Adapter      webgpu.Adapter
	Device       webgpu.Device
	Context      webgpu.CanvasContext
	Format       string
	Capabilities *Capabilities

	// Encoder is the frame's command encoder (nil outside BeginFrame/EndFrame).
	Encoder        webgpu.CommandEncoder
	CurrentTexture webgpu.Texture
	SwapchainView  webgpu.TextureView

	RenderScale float32
	DoFSR       bool

	// DefaultTextureView is a 1x1 white texture bound where a material has
	// no texture; DefaultSampler is linear/repeat, ClampSampler linear/clamp.
	DefaultTextureView webgpu.TextureView
	DefaultSampler     webgpu.Sampler
	ClampSampler       webgpu.Sampler

	mipmapModule    webgpu.ShaderModule
	mipmapPipelines map[string]webgpu.RenderPipeline
	// mipmapBG* are reused by GenerateMipmaps for the per-level bind group.
	mipmapEntries []webgpu.BindGroupEntry
	ready         bool

	// Device loss (see OnLost): handler and the recorded loss, if any.
	onLost      func(reason, message string)
	lost        bool
	lostReason  string
	lostMessage string
}

// NewBackend creates an uninitialized backend; call Init (browser) or
// InitWithDevice (tests) before creating resources.
func NewBackend() *Backend {
	return &Backend{
		Format:          "bgra8unorm",
		Capabilities:    &Capabilities{MaxTextureSize: 8192, MaxAnisotropy: 16},
		RenderScale:     1.0,
		mipmapPipelines: make(map[string]webgpu.RenderPipeline),
		mipmapEntries:   []webgpu.BindGroupEntry{bindingEntry(0, nil), bindingEntry(1, nil)},
	}
}

// Ready reports whether a device is attached.
func (b *Backend) Ready() bool { return b.ready }

// Init creates the canvas and asynchronously requests adapter + device.
// onReady(true) fires once device resources exist; onReady(false) when
// WebGPU is unavailable or acquisition fails.
func (b *Backend) Init(onReady func(ok bool)) {
	fail := func() {
		if b.Canvas != nil && b.Canvas.parentNode != nil {
			b.Canvas.parentNode.removeChild(b.Canvas)
			b.Canvas = nil
		}
		if onReady != nil {
			onReady(false)
		}
	}

	if navigator == nil || navigator.gpu == nil {
		if console != nil && console.warn != nil {
			console.warn("[WebGPU] navigator.gpu not supported in this environment")
		}
		fail()
		return
	}
	if document == nil || document.createElement == nil {
		fail()
		return
	}

	canvas := document.createElement("canvas").(dom.HTMLCanvasElement)
	canvas.id = "context"
	canvas.style.cssText = "background:#000;position:fixed;top:0;left:0;width:100dvw;height:100dvh;display:block;z-index:0;"
	if document.body != nil {
		document.body.appendChild(canvas)
	}
	b.Canvas = canvas

	if navigator.gpu.requestAdapter == nil {
		fail()
		return
	}
	p := navigator.gpu.requestAdapter(map[string]any{"powerPreference": "high-performance"})
	if p == nil || p.then == nil {
		fail()
		return
	}
	p.then(func(adapter any) {
		if adapter == nil || adapter.requestDevice == nil {
			fail()
			return
		}
		b.Adapter = adapter.(webgpu.Adapter)
		adapter.requestDevice().then(func(device any) {
			if device == nil {
				fail()
				return
			}
			var ctx any
			if canvas.getContext != nil {
				ctx = canvas.getContext("webgpu")
			}
			if ctx == nil {
				fail()
				return
			}
			format := "bgra8unorm"
			if navigator.gpu.getPreferredCanvasFormat != nil {
				format = navigator.gpu.getPreferredCanvasFormat()
			}
			b.Format = format
			b.InitWithDevice(device, ctx)
			if onReady != nil {
				onReady(true)
			}
		}, func(err any) {
			if console != nil && console.warn != nil {
				console.warn("[WebGPU] requestDevice failed", err)
			}
			fail()
		})
	}, func(err any) {
		if console != nil && console.warn != nil {
			console.warn("[WebGPU] requestAdapter failed", err)
		}
		fail()
	})
}

// InitWithDevice attaches an already-acquired device and canvas context
// (any WebGPU-shaped object; tests pass a fake) and creates the default
// resources.
func (b *Backend) InitWithDevice(device any, context any) {
	b.Device = device.(webgpu.Device)
	b.Context = context.(webgpu.CanvasContext)
	b.watchDevice(b.Device)
	b.configureContext()

	whiteData := []uint8{255, 255, 255, 255}
	tex := b.Device.createTexture(map[string]any{
		"label":  "default-white",
		"size":   map[string]any{"width": 1, "height": 1, "depthOrArrayLayers": 1},
		"format": FormatRGBA8,
		"usage":  TextureUsageTextureBinding | TextureUsageCopyDst,
	})
	b.Device.queue.writeTexture(
		map[string]any{"texture": tex},
		whiteData,
		map[string]any{"bytesPerRow": 4, "rowsPerImage": 1},
		map[string]any{"width": 1, "height": 1},
	)
	b.DefaultTextureView = tex.createView()

	b.DefaultSampler = b.CreateSampler("repeat", "linear", "linear", "linear", 1)
	b.ClampSampler = b.CreateSampler("clamp-to-edge", "linear", "linear", "linear", 1)
	b.mipmapModule = b.CreateShaderModule("mipmap-blit", mipmapBlitWGSL)
	b.ready = true
}

func (b *Backend) configureContext() {
	if b.Context == nil || b.Device == nil {
		return
	}
	b.Context.configure(map[string]any{
		"device":    b.Device,
		"format":    b.Format,
		"alphaMode": "opaque",
		"usage":     TextureUsageRenderAttachment | TextureUsageCopySrc,
	})
}

// Dispose destroys the device and removes the canvas.
func (b *Backend) Dispose() {
	if b.Device != nil && b.Device.destroy != nil {
		b.Device.destroy()
	}
	b.Device = nil
	if b.Canvas != nil && b.Canvas.parentNode != nil {
		b.Canvas.parentNode.removeChild(b.Canvas)
	}
	b.Canvas = nil
	b.Context = nil
	b.Adapter = nil
	b.ready = false
}

// watchDevice logs uncaptured validation/out-of-memory errors and reports a
// lost device through OnDeviceLost.
func (b *Backend) watchDevice(device webgpu.Device) {
	device.onuncapturederror = func(evt dom.Event) any {
		if console != nil && console.error != nil {
			console.error("[WebGPU] Uncaptured error", evt)
		}
		return nil
	}
	if device.lost != nil {
		b.awaitDeviceLost(device)
	}
}

async func (b *Backend) awaitDeviceLost(device webgpu.Device) {
	info := await device.lost
	// Dispose (or a later InitWithDevice) already let go of this device.
	if b.Device != device {
		return
	}
	b.ready = false
	b.lost = true
	b.lostReason = info.reason
	b.lostMessage = info.message
	if console != nil && console.error != nil {
		console.error("[WebGPU] Device lost (" + info.reason + "): " + info.message)
	}
	if b.onLost != nil {
		b.onLost(info.reason, info.message)
	}
}

// OnLost registers fn to run once when the device is lost for any reason
// other than Dispose (driver reset, GPU process crash, background eviction).
// The backend has already stopped accepting frames (Ready is false). A loss
// that happened before registration is reported immediately.
func (b *Backend) OnLost(fn func(reason, message string)) {
	b.onLost = fn
	if b.lost && fn != nil {
		fn(b.lostReason, b.lostMessage)
	}
}

// BeginFrame acquires the swapchain texture and opens the command encoder.
func (b *Backend) BeginFrame() {
	if !b.ready {
		return
	}
	if b.Context != nil {
		b.CurrentTexture = b.Context.getCurrentTexture()
		b.SwapchainView = b.CurrentTexture.createView()
	}
	b.Encoder = b.Device.createCommandEncoder()
}

// EndFrame submits the frame's command buffer.
func (b *Backend) EndFrame() {
	if b.Encoder == nil {
		return
	}
	cmd := b.Encoder.finish()
	b.Device.queue.submit([]webgpu.CommandBuffer{cmd})
	b.Encoder = nil
	b.CurrentTexture = nil
	b.SwapchainView = nil
}

// ---------------------------------------------------------------------------
// Buffers
// ---------------------------------------------------------------------------

func toBufferSource(data any) any {
	if data == nil || ArrayBuffer.isView(data) {
		return data
	}
	switch d := data.(type) {
	case []float32:
		out := make([]float32, len(d))
		copy(out, d)
		return out
	case []uint32:
		out := make([]uint32, len(d))
		copy(out, d)
		return out
	case []uint8:
		out := make([]uint8, len(d))
		copy(out, d)
		return out
	default:
		return data
	}
}

// CreateBuffer allocates byteLength bytes (4-byte aligned) with usage and
// optionally uploads data (a typed array) at offset 0.
func (b *Backend) CreateBuffer(label string, byteLength int, usage int, data any) webgpu.Buffer {
	if byteLength < 4 {
		byteLength = 4
	}
	buf := b.Device.createBuffer(map[string]any{
		"label": label,
		"size":  align4(byteLength),
		"usage": usage | BufferUsageCopyDst,
	})
	if data != nil {
		b.Device.queue.writeBuffer(buf, 0, toBufferSource(data))
	}
	return buf
}

// CreateFloatBuffer uploads data into a new buffer with usage.
func (b *Backend) CreateFloatBuffer(label string, data []float32, usage int) webgpu.Buffer {
	return b.CreateBuffer(label, len(data)*4, usage, data)
}

// CreateIndexBuffer uploads 32-bit indices.
func (b *Backend) CreateIndexBuffer(label string, data []uint32) webgpu.Buffer {
	return b.CreateBuffer(label, len(data)*4, BufferUsageIndex, data)
}

// CreateByteBuffer uploads bytes into a new buffer with usage.
func (b *Backend) CreateByteBuffer(label string, data []uint8, usage int) webgpu.Buffer {
	return b.CreateBuffer(label, len(data), usage, data)
}

// WriteBuffer schedules a full upload of data at byte offset.
func (b *Backend) WriteBuffer(buf webgpu.Buffer, offset int, data any) {
	if buf == nil || data == nil {
		return
	}
	b.Device.queue.writeBuffer(buf, offset, toBufferSource(data))
}

// WriteBufferRange uploads count elements of data starting at element 0.
func (b *Backend) WriteBufferRange(buf webgpu.Buffer, offset int, data any, count int) {
	b.WriteBufferSlice(buf, offset, data, 0, count)
}

// WriteBufferSlice uploads data[dataOffset:dataOffset+count] (elements) to
// byte offset.
func (b *Backend) WriteBufferSlice(buf webgpu.Buffer, offset int, data any, dataOffset, count int) {
	if buf == nil || data == nil || count <= 0 {
		return
	}
	b.Device.queue.writeBuffer(buf, offset, toBufferSource(data), dataOffset, count)
}

// DestroyBuffer releases buf (nil-safe).
func (b *Backend) DestroyBuffer(buf webgpu.Buffer) {
	if buf != nil {
		buf.destroy()
	}
}

// ---------------------------------------------------------------------------
// Shader modules, layouts, bind groups
// ---------------------------------------------------------------------------

// CreateShaderModule compiles WGSL.
func (b *Backend) CreateShaderModule(label, code string) webgpu.ShaderModule {
	return b.Device.createShaderModule(map[string]any{"label": label, "code": code})
}

// CreateBindGroupLayout wraps device.createBindGroupLayout.
func (b *Backend) CreateBindGroupLayout(label string, entries []webgpu.BindGroupLayoutEntry) webgpu.BindGroupLayout {
	return b.Device.createBindGroupLayout(map[string]any{"label": label, "entries": entries})
}

// CreatePipelineLayout wraps device.createPipelineLayout.
func (b *Backend) CreatePipelineLayout(label string, layouts []webgpu.BindGroupLayout) webgpu.PipelineLayout {
	return b.Device.createPipelineLayout(map[string]any{"label": label, "bindGroupLayouts": layouts})
}

// CreateBindGroup wraps device.createBindGroup.
func (b *Backend) CreateBindGroup(label string, layout webgpu.BindGroupLayout, entries []webgpu.BindGroupEntry) webgpu.BindGroup {
	return b.Device.createBindGroup(map[string]any{"label": label, "layout": layout, "entries": entries})
}

// ---------------------------------------------------------------------------
// Textures and samplers
// ---------------------------------------------------------------------------

// CreateSampler creates a filtering sampler.
func (b *Backend) CreateSampler(wrap, minFilter, magFilter, mipFilter string, anisotropy int) webgpu.Sampler {
	if anisotropy < 1 {
		anisotropy = 1
	}
	if anisotropy > b.Capabilities.MaxAnisotropy {
		anisotropy = b.Capabilities.MaxAnisotropy
	}
	return b.Device.createSampler(map[string]any{
		"magFilter":     magFilter,
		"minFilter":     minFilter,
		"mipmapFilter":  mipFilter,
		"addressModeU":  wrap,
		"addressModeV":  wrap,
		"maxAnisotropy": anisotropy,
	})
}

// CreateGPUTexture allocates a 2D texture.
func (b *Backend) CreateGPUTexture(label string, w, h, mipLevels int, format string, usage int) webgpu.Texture {
	return b.Device.createTexture(map[string]any{
		"label":         label,
		"size":          map[string]any{"width": w, "height": h, "depthOrArrayLayers": 1},
		"mipLevelCount": mipLevels,
		"format":        format,
		"usage":         usage,
	})
}

// WriteTexture uploads tightly packed RGBA8 pixels into mip 0.
func (b *Backend) WriteTexture(tex webgpu.Texture, w, h int, data []uint8) {
	if tex == nil || data == nil {
		return
	}
	b.Device.queue.writeTexture(
		map[string]any{"texture": tex},
		data,
		map[string]any{"bytesPerRow": w * 4, "rowsPerImage": h},
		map[string]any{"width": w, "height": h},
	)
}

// CopyImageToTexture copies a decoded image/bitmap into mip 0.
func (b *Backend) CopyImageToTexture(tex webgpu.Texture, image any, w, h int) {
	if tex == nil || image == nil {
		return
	}
	b.Device.queue.copyExternalImageToTexture(
		map[string]any{"source": image},
		map[string]any{"texture": tex},
		map[string]any{"width": w, "height": h},
	)
}

func (b *Backend) mipmapPipeline(format string) webgpu.RenderPipeline {
	if p, ok := b.mipmapPipelines[format]; ok {
		return p
	}
	pipeline := b.Device.createRenderPipeline(map[string]any{
		"label":  "mipmap-" + format,
		"layout": "auto",
		"vertex": map[string]any{"module": b.mipmapModule, "entryPoint": "vs_main"},
		"fragment": map[string]any{
			"module":     b.mipmapModule,
			"entryPoint": "fs_main",
			"targets":    []webgpu.ColorTargetState{colorTarget(format, nil)},
		},
		"primitive": map[string]any{"topology": "triangle-strip"},
	})
	b.mipmapPipelines[format] = pipeline
	return pipeline
}

// GenerateMipmaps renders each mip level from the previous one on its own
// command encoder (safe to call outside a frame).
func (b *Backend) GenerateMipmaps(tex webgpu.Texture, format string, mipLevels int) {
	if !b.ready || tex == nil || mipLevels <= 1 {
		return
	}
	pipeline := b.mipmapPipeline(format)
	encoder := b.Device.createCommandEncoder()
	layout := pipeline.getBindGroupLayout(0)

	srcView := tex.createView(map[string]any{"baseMipLevel": 0, "mipLevelCount": 1})
	for i := 1; i < mipLevels; i++ {
		dstView := tex.createView(map[string]any{"baseMipLevel": i, "mipLevelCount": 1})
		var colorAtt webgpu.RenderPassColorAttachment = map[string]any{"view": dstView, "loadOp": "clear", "storeOp": "store"}
		pass := encoder.beginRenderPass(map[string]any{
			"colorAttachments": []webgpu.RenderPassColorAttachment{colorAtt},
		})
		pass.setPipeline(pipeline)
		b.mipmapEntries[0] = bindingEntry(0, b.DefaultSampler)
		b.mipmapEntries[1] = bindingEntry(1, srcView)
		pass.setBindGroup(0, b.CreateBindGroup("mipmap", layout, b.mipmapEntries), noOffsets)
		pass.draw(4, 1, 0, 0)
		pass.end()
		srcView = dstView
	}
	b.Device.queue.submit([]webgpu.CommandBuffer{encoder.finish()})
}

// noOffsets is the empty dynamic-offset list for static bind groups.
var noOffsets = []int{}

// ---------------------------------------------------------------------------
// Canvas / sizing
// ---------------------------------------------------------------------------

// GetCanvas returns the swapchain canvas element.
func (b *Backend) GetCanvas() dom.HTMLCanvasElement { return b.Canvas }

func devicePixelRatio() float64 {
	if window != nil && window.devicePixelRatio > 0 {
		return window.devicePixelRatio
	}
	return 1.0
}

// GetNativeWidth is the canvas CSS width in device pixels.
func (b *Backend) GetNativeWidth() int {
	if b.Canvas == nil {
		return 0
	}
	return int(float64(b.Canvas.clientWidth) * devicePixelRatio())
}

// GetNativeHeight is the canvas CSS height in device pixels.
func (b *Backend) GetNativeHeight() int {
	if b.Canvas == nil {
		return 0
	}
	return int(float64(b.Canvas.clientHeight) * devicePixelRatio())
}

func (b *Backend) scale() float32 {
	if b.RenderScale <= 0 {
		return 1.0
	}
	return b.RenderScale
}

// GetWidth is the internal render width (native × RenderScale).
func (b *Backend) GetWidth() int {
	return int(float32(b.GetNativeWidth()) * b.scale())
}

// GetHeight is the internal render height (native × RenderScale).
func (b *Backend) GetHeight() int {
	return int(float32(b.GetNativeHeight()) * b.scale())
}

// GetAspectRatio is width/height of the render target.
func (b *Backend) GetAspectRatio() float32 {
	h := b.GetHeight()
	if h <= 0 {
		return 1.0
	}
	return float32(b.GetWidth()) / float32(h)
}

// SwapchainWidth is the backing size of the canvas (native when FSR
// upscales, otherwise the scaled render size).
func (b *Backend) SwapchainWidth() int {
	if b.DoFSR {
		return b.GetNativeWidth()
	}
	return b.GetWidth()
}

// SwapchainHeight mirrors SwapchainWidth.
func (b *Backend) SwapchainHeight() int {
	if b.DoFSR {
		return b.GetNativeHeight()
	}
	return b.GetHeight()
}

// Resize sizes the canvas backing store and reconfigures the swapchain.
func (b *Backend) Resize() {
	if b.Canvas == nil {
		return
	}
	b.Canvas.width = b.SwapchainWidth()
	b.Canvas.height = b.SwapchainHeight()
	b.configureContext()
}
