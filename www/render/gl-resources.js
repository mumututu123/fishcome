export function checkGL(gl, label) {
  const error = gl.getError?.();
  if (error !== undefined && error !== gl.NO_ERROR) throw new Error(`WebGL ${label}: ${error}`);
}

// Own allocations immediately, including allocations that returned an error.
export class GLResources {
  constructor(gl) { this.gl = gl; this.objects = []; }
  create(kind, ...args) {
    const object = this.gl['create' + kind](...args);
    if (!object) throw new Error(`WebGL create${kind} failed`);
    this.objects.push([kind, object]);
    checkGL(this.gl, 'create' + kind);
    return object;
  }
  remove(kind, object) {
    this.gl['delete' + kind](object);
    const i = this.objects.findIndex(item => item[1] === object);
    if (i >= 0) this.objects.splice(i, 1);
  }
  program(vertex, fragment) {
    const gl = this.gl, result = this.create('Program'), shaders = [];
    for (const [type, source] of [[gl.VERTEX_SHADER, vertex], [gl.FRAGMENT_SHADER, fragment]]) {
      const shader = this.create('Shader', type);
      shaders.push(shader);
      gl.shaderSource(shader, source);
      gl.compileShader(shader);
      if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) throw new Error('WebGL shader: ' + gl.getShaderInfoLog(shader));
      gl.attachShader(result, shader);
    }
    gl.linkProgram(result);
    if (!gl.getProgramParameter(result, gl.LINK_STATUS)) throw new Error('WebGL program: ' + gl.getProgramInfoLog(result));
    checkGL(gl, 'linkProgram');
    for (const shader of shaders) {
      gl.detachShader?.(result, shader);
      this.remove('Shader', shader);
    }
    return result;
  }
  buffer(fields, data, instanced = false) {
    const gl = this.gl, vao = this.create('VertexArray'), buffer = this.create('Buffer');
    const stride = fields.reduce((a, b) => a + b, 0);
    gl.bindVertexArray(vao);
    gl.bindBuffer(gl.ARRAY_BUFFER, buffer);
    if (data) { gl.bufferData(gl.ARRAY_BUFFER, data, gl.STATIC_DRAW); checkGL(gl, 'static buffer upload'); }
    let offset = 0;
    for (let i = 0; i < fields.length; i++) {
      gl.enableVertexAttribArray(i);
      gl.vertexAttribPointer(i, fields[i], gl.FLOAT, false, stride * 4, offset * 4);
      if (instanced) gl.vertexAttribDivisor(i, 1);
      offset += fields[i];
    }
    checkGL(gl, 'vertex attributes');
    return { vao, buffer, stride };
  }
  dispose() {
    if (!this.objects.length) return;
    const gl = this.gl;
    const owned = object => this.objects.some(item => item[1] === object);
    if (owned(gl.getParameter?.(gl.CURRENT_PROGRAM))) gl.useProgram(null);
    if (owned(gl.getParameter?.(gl.VERTEX_ARRAY_BINDING))) gl.bindVertexArray(null);
    if (owned(gl.getParameter?.(gl.ARRAY_BUFFER_BINDING))) gl.bindBuffer(gl.ARRAY_BUFFER, null);
    for (const [kind, object] of this.objects) gl['delete' + kind](object);
    this.objects.length = 0;
  }
}

export function uniforms(gl, program, names) {
  return Object.fromEntries(names.map(name => [name, gl.getUniformLocation(program, name)]));
}

export function captureBindings(gl) {
  const program = gl.getParameter?.(gl.CURRENT_PROGRAM) || null;
  const vao = gl.getParameter?.(gl.VERTEX_ARRAY_BINDING) || null;
  const buffer = gl.getParameter?.(gl.ARRAY_BUFFER_BINDING) || null;
  return () => {
    gl.useProgram(program);
    gl.bindVertexArray(vao);
    gl.bindBuffer(gl.ARRAY_BUFFER, buffer);
  };
}