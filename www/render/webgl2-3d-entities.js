import { GLResources, checkGL, captureBindings, uniforms } from './gl-resources.js';
import { GLYPH_FRAGMENT } from './glyph-fragment.js';
import { JELLY_LINK_VERTEX, JELLY_LINK_FRAGMENT, JELLY_BEAD_VERTEX, JELLY_BEAD_FRAGMENT,
  SCENE_BEAD_VERTEX, SCENE_BEAD_FRAGMENT, JELLY_INK_VERTEX } from './jelly-shader.js';
import { advanceSwimMotion } from '../swim-visual.js';
import { jellyPhase } from '../jelly-bead.js';
import { deltaX } from '../geography.js';
import { EYES } from '../world-constants.js';

const STRIDE = 26;
const DIRECTIONS = [[1,0],[0,1],[1,1],[-1,1]];
function rgb(color) {
  if (/^#[a-f0-9]{3}$/i.test(color)) color='#'+color.slice(1).split('').map(c=>c+c).join('');
  const n = /^#[a-f0-9]{6}$/i.test(color) ? parseInt(color.slice(1),16) : 0x83aab9;
  return [ (n>>16&255)/255, (n>>8&255)/255, (n&255)/255 ];
}
const EMPTY_SHAPE={minX:0,maxX:0,minY:0,maxY:0};
const STILL={swimTime:0,activity:0,turn:0,dx:1,dy:0};
const key=(x,y)=>x+','+y;
const makeShape=()=>({minX:Infinity,maxX:-Infinity,minY:Infinity,maxY:-Infinity});

class Stream {
  constructor(resources) {
    Object.assign(this,resources.buffer([4,4,4,4,4,4,2],null,true));
    this.data=new Float32Array(STRIDE*256);this.count=0;
  }
  reserve(){
    let i=this.count++*STRIDE;
    if(i+STRIDE>this.data.length){const data=new Float32Array(this.data.length*2);data.set(this.data);this.data=data;}
    return i;
  }
}

export class WebGL2Entities3D {
  #topologyBuildCount=0;
  get topologyBuildCount(){return this.#topologyBuildCount;}
  constructor(gl) {
    this.gl=gl;this.resources=new GLResources(gl);
    this.fishSwim=new Map();this.fishPhases=new Map();this.fishShapes=new Map();
    this.fishLinks=new Map();this.colors=new Map();
    this.inkRecords=[];this.inkCache=new Map();this.visibleRuns=[];
    const restore=captureBindings(gl);
    try {
      for(const [name,vertex,fragment] of [
        ['link',JELLY_LINK_VERTEX,JELLY_LINK_FRAGMENT],['jelly',JELLY_BEAD_VERTEX,JELLY_BEAD_FRAGMENT],
        ['scene',SCENE_BEAD_VERTEX,SCENE_BEAD_FRAGMENT],['ink',JELLY_INK_VERTEX,GLYPH_FRAGMENT]
      ]){
        const program=this.resources.program(vertex,fragment);
        this[name]={program,u:uniforms(gl,program,['viewport','uSize','uTime','uReduced','uWorldCells','uIncludeObserved','uFishState'])};
      }
      gl.useProgram(this.ink.program);
      for(let i=0;i<8;i++) gl.uniform1i(gl.getUniformLocation(this.ink.program,'uAtlas'+i),i);
      this.bodies=new Stream(this.resources);this.inks=new Stream(this.resources);
      this.staticBodies=new Stream(this.resources);this.staticLinks=new Stream(this.resources);this.staticInks=new Stream(this.resources);
      this.stateTexture=this.resources.create('Texture');
      this.stateCapacity=0;
      this.stateData=new Float32Array(0);
      this.staticStyles=[];this.staticInkRecords=[];this.runInfos=[];
      checkGL(gl,'entity initialization');
    }catch(error){this.dispose();throw error;}
    finally{restore();}
  }
  color(value){
    const color=value??'#ffffff';
    let result=this.colors.get(color);
    if(!result){result=rgb(color);this.colors.set(color,result);}
    return result;
  }
  updateTopology(v){
    if(this.revision===v.revision && (this.source===v.fishes ||
            ((v.revision!=null || (v.fishGlyphPalette && v.fishGlyphPalette===this.palette)) &&
        this.source?.length===v.fishes.length && this.source?.[0]?.cells===v.fishes[0]?.cells)))return;
    this.source=v.fishes;this.revision=v.revision;this.palette=v.fishGlyphPalette;this.#topologyBuildCount++;
    this.fishShapes.clear();this.fishLinks.clear();this.colors.clear();
    const groups=new Map();
    this.runInfos.length=0;
    for(const run of v.fishes){
      let group=groups.get(run.id);
      if(!group){group={shape:makeShape(),cells:new Map(),state:this.fishSwim.get(run.id)};groups.set(run.id,group);this.fishShapes.set(run.id,group.shape);}
      const b=group.shape, records=[];
      for(const c of run.cells){
        b.minX=Math.min(b.minX,c.x);b.maxX=Math.max(b.maxX,c.x);b.minY=Math.min(b.minY,c.y);b.maxY=Math.max(b.maxY,c.y);
        const record={c,color:this.color(c.color),glow:EYES.has(c.ch)?1:0,links:[]};
        records.push(record);group.cells.set(key(c.x,c.y),record);
      }
      const local=new Float64Array(records.length*2), ids=[], glyphs=new Uint8Array(records.length);
      for(let i=0;i<records.length;i++){
        const c=records[i].c;local[2*i]=c.x;local[2*i+1]=c.y;ids.push(c.id);glyphs[i]=c.ch&&c.ch!==' '?1:0;
      }
      this.runInfos.push({group,shape:b,records,local,ids,glyphs,run:null,phase:0,state:null,vertical:0,baseX:0,baseY:0});
    }
    for(const [id,group] of groups){
      const links=[];
      for(const record of group.cells.values())for(const [dx,dy] of DIRECTIONS){
        if(group.cells.has(key(record.c.x+dx,record.c.y+dy))){const link={record,dx,dy};links.push(link);record.links.push(link);}
      }
      this.fishLinks.set(id,links);
      group.cells.clear();
      if(!this.fishPhases.has(id))this.fishPhases.set(id,jellyPhase(id));
    }
    for(const id of this.fishSwim.keys())if(!groups.has(id))this.fishSwim.delete(id);
    for(const id of this.fishPhases.keys())if(!groups.has(id))this.fishPhases.delete(id);
    const bodies=this.staticBodies,links=this.staticLinks,inks=this.staticInks;
    bodies.count=links.count=inks.count=0;
    this.staticStyles.length=this.staticInkRecords.length=0;
    const styles=new Map();
    for(let index=0;index<this.runInfos.length;index++){
      const info=this.runInfos[index],run=v.fishes[index];
      info.run=run;info.phase=this.fishPhases.get(run.id);
      for(const record of info.records){
        const c=record.c;
        this.put(bodies,index,0,c,record.color,1,record.glow,info);
        if(c.ch&&c.ch!==' '){
          const color=c.color??'#ffffff',k=c.ch+'\0'+color+'\0'+record.glow;
          let style=styles.get(k);
          if(!style){style={ch:c.ch,color,glow:!!record.glow,entry:null};styles.set(k,style);this.staticStyles.push(style);}
          const offset=this.put(inks,index,0,c,record.color,1,record.glow,info);
          this.staticInkRecords.push({offset,style});
        }
        for(const link of record.links){
          const offset=this.put(links,index,0,c,record.color,1,record.glow,info);
          links.data[offset+20]=link.dx;links.data[offset+21]=link.dy;
        }
      }
    }
    this.uploadStatic(bodies);this.uploadStatic(links);
    this.inkDirty=true;
  }
  uploadStatic(stream){
    const gl=this.gl;
    gl.bindBuffer(gl.ARRAY_BUFFER,stream.buffer);
    gl.bufferData(gl.ARRAY_BUFFER,stream.data,gl.STATIC_DRAW,0,stream.count*STRIDE);
    checkGL(gl,'static fish topology upload');
  }
  uploadState(count){
    const gl=this.gl;
    gl.activeTexture(gl.TEXTURE0+8);gl.bindTexture(gl.TEXTURE_2D,this.stateTexture);
    if(count>this.stateCapacity){
      const capacity=128*2**Math.ceil(Math.log2(Math.ceil(count/128)));
      const data=new Float32Array(capacity*8);
      gl.texImage2D(gl.TEXTURE_2D,0,gl.RGBA32F,256,capacity/128,0,gl.RGBA,gl.FLOAT,null);
      gl.texParameteri(gl.TEXTURE_2D,gl.TEXTURE_MIN_FILTER,gl.NEAREST);
      gl.texParameteri(gl.TEXTURE_2D,gl.TEXTURE_MAG_FILTER,gl.NEAREST);
      gl.texParameteri(gl.TEXTURE_2D,gl.TEXTURE_WRAP_S,gl.CLAMP_TO_EDGE);
      gl.texParameteri(gl.TEXTURE_2D,gl.TEXTURE_WRAP_T,gl.CLAMP_TO_EDGE);
      checkGL(gl,'fish state texture allocation');
      this.stateCapacity=capacity;this.stateData=data;
    }
    gl.activeTexture(gl.TEXTURE0);
  }
  begin(r,v,now){
    this.r=r;this.v=v;this.time=v.reducedMotion?0:(Number.isFinite(now)?now/1000:0);
    this.updateTopology(v);
    this.inkCache.clear();this.visibleRuns.length=0;
    const count=v.fishes.length;
    if(!count)return;
    const growing=count>this.stateCapacity;
    if(growing)this.uploadState(count);
    const data=this.stateData,s=r.size,half=r.width/(2*s)+2,cam=r.cameraX;
    // The pure motion routine copies its input; sharing the temporary sample
    // avoids a second per-fish allocation on every interpolated frame.
    const sample={x:0,y:0,facing:1,cx:0,cy:0};
    for(let index=0;index<count;index++){
      const run=v.fishes[index],info=this.runInfos[index],shape=info.shape,offset=index*8;
      const baseX=deltaX(run.x,cam),baseY=r.screenY(run.y);
      if(!run.cells.length){data[offset+3]=0;continue;}
      let state=info.group.state;
      const x=run.x+run.facing*(shape.minX+shape.maxX)/2,y=run.y+(shape.minY+shape.maxY)/2;
      if(!state || state.time!==this.time || state.facing!==run.facing || state.x!==x || state.y!==y || state.cx!==(run.cx??0) || state.cy!==(run.cy??0)){
        sample.x=x;sample.y=y;sample.facing=run.facing;sample.cx=run.cx??0;sample.cy=run.cy??0;
        state=advanceSwimMotion(v.reducedMotion?undefined:state,sample,this.time);
        info.group.state=state;
        this.fishSwim.set(run.id,state);
      }
      if(baseY+shape.maxY*s < -2*s || baseY+shape.minY*s > r.height+s ||
        Math.abs(baseX)>half+Math.max(Math.abs(shape.minX),Math.abs(shape.maxX))){data[offset+3]=0;continue;}
      const vertical=shape.maxY>shape.minY && shape.maxY-shape.minY >=(shape.maxX-shape.minX)*.75 && Math.abs(state.dy)>Math.abs(state.dx)*1.2?Math.sign(state.dy):0;
      info.run=run;info.state=state;info.vertical=vertical;info.baseX=baseX;info.baseY=baseY;
      this.visibleRuns.push(info);
      data[offset]=baseX;data[offset+1]=baseY;data[offset+2]=run.facing;data[offset+3]=run.id===v.observedFish?2:1;
      data[offset+4]=state.swimTime;data[offset+5]=state.activity;data[offset+6]=state.turn;data[offset+7]=vertical;
    }
    const gl=this.gl;
    gl.activeTexture(gl.TEXTURE0+8);gl.bindTexture(gl.TEXTURE_2D,this.stateTexture);
    gl.texSubImage2D(gl.TEXTURE_2D,0,0,0,256,Math.ceil(count/128),gl.RGBA,gl.FLOAT,data);
    if(growing)checkGL(gl,'fish state upload');
    gl.activeTexture(gl.TEXTURE0);
  }
  drawStatic(stream,kind,includeObserved=false){
    if(!stream.count||!this.visibleRuns.length)return;
    const gl=this.gl,r=this.r,{program,u}=this[kind];
    gl.useProgram(program);gl.uniform2f(u.viewport,r.width,r.height);gl.uniform1f(u.uSize,r.size);
    gl.uniform1f(u.uTime,this.time);gl.uniform1i(u.uReduced,this.v.reducedMotion?1:0);
    gl.uniform1i(u.uWorldCells,1);gl.uniform1i(u.uIncludeObserved,includeObserved?1:0);
    gl.uniform1i(u.uFishState,8);
    gl.bindVertexArray(stream.vao);
    gl.drawArraysInstanced(gl.TRIANGLE_STRIP,0,4,stream.count);
    r.drawCalls++;
  }
  bindAtlas(){
    const gl=this.gl,pages=this.r.atlas.pages;
    for(let i=0;i<8;i++){gl.activeTexture(gl.TEXTURE0+i);gl.bindTexture(gl.TEXTURE_2D,(pages[i]??pages[0]).texture);}
    gl.activeTexture(gl.TEXTURE0);
  }
  staticInk(){
    if(!this.staticInks.count||!this.visibleRuns.length)return true;
    const r=this.r;
    let overflow=false;
    // Pin every referenced UV for this epoch before submitting static geometry.
    // If the atlas cannot hold all styles at once, use the ordinary streaming path.
    for(const style of this.staticStyles){
      const entry=r.atlas.acquire(style.ch,style.color,r.pixelSize,style.glow,()=>{overflow=true;r.flush();},'jellyInk');
      if(entry!==style.entry){style.entry=entry;this.inkDirty=true;}
      if(overflow){this.inkDirty=true;return false;}
    }
    if(this.inkDirty){
      const data=this.staticInks.data;
      for(const {offset:i,style:{entry}} of this.staticInkRecords){
        data[i+20]=entry.u0;data[i+21]=entry.v0;data[i+22]=entry.u1;data[i+23]=entry.v1;
        data[i+24]=entry.padRatio;data[i+25]=entry.page;
      }
      this.uploadStatic(this.staticInks);this.inkDirty=false;
    }
    this.bindAtlas();this.drawStatic(this.staticInks,'ink');
    return true;
  }
  put(stream,x,y,c,color,alpha,glow,info=null){
    const i=stream.reserve(),d=stream.data,shape=info?.shape??EMPTY_SHAPE,state=info?.state??STILL;
    d[i]=x;d[i+1]=y;d[i+2]=c.x??0;d[i+3]=c.y??0;
    d[i+4]=color[0];d[i+5]=color[1];d[i+6]=color[2];d[i+7]=alpha;
    d[i+8]=info?.run.facing??1;d[i+9]=info?.phase??0;d[i+10]=glow;d[i+11]=info?0:1;
    d[i+12]=shape.minX;d[i+13]=shape.maxX;d[i+14]=shape.minY;d[i+15]=shape.maxY;
    d[i+16]=state.swimTime;d[i+17]=state.activity;d[i+18]=state.turn;d[i+19]=info?.vertical??0;
    return i;
  }
  draw(stream,kind){
    if(!stream.count)return;
    const gl=this.gl,r=this.r,{program,u}=this[kind];
    gl.useProgram(program);gl.uniform2f(u.viewport,r.width,r.height);gl.uniform1f(u.uSize,r.size);
    gl.uniform1f(u.uTime,this.time);gl.uniform1i(u.uReduced,this.v.reducedMotion?1:0);
    gl.uniform1i(u.uWorldCells,0);gl.uniform1i(u.uFishState,8);
    gl.bindVertexArray(stream.vao);gl.bindBuffer(gl.ARRAY_BUFFER,stream.buffer);
    gl.bufferData(gl.ARRAY_BUFFER,stream.data,gl.STREAM_DRAW,0,stream.count*STRIDE);
    if(!stream.uploaded || stream.uploaded<stream.data.length){checkGL(gl,'dynamic entity upload');stream.uploaded=stream.data.length;}
    gl.drawArraysInstanced(gl.TRIANGLE_STRIP,0,4,stream.count);
    stream.count=0;r.drawCalls++;
  }
  flushInk(){
    if(!this.inks.count)return;
    const r=this.r,gl=this.gl,pages=r.atlas.pages;
    for(let i=0;i<8;i++){gl.activeTexture(gl.TEXTURE0+i);gl.bindTexture(gl.TEXTURE_2D,(pages[i]??pages[0]).texture);}
    gl.activeTexture(gl.TEXTURE0);this.draw(this.inks,'ink');
  }
  flushAtlasConsumers(){
    this.flushInk();
    this.inkCache.clear();
  }
  emitInk(c,color,x,y,alpha,glow,style,info){
    if(!c.ch||c.ch===' ')return;
    color??='#ffffff';
    const r=this.r,cacheKey=style+'\0'+c.ch+'\0'+color+'\0'+glow;
    let entry=this.inkCache.get(cacheKey);
    if(!entry){
      entry=r.atlas.acquire(c.ch,color,r.pixelSize,glow,r.flush,style);
      this.inkCache.set(cacheKey,entry);
    }
    const i=this.put(this.inks,x,y,c,this.color(color),alpha,glow,info),d=this.inks.data;
    d[i+20]=entry.u0;d[i+21]=entry.v0;d[i+22]=entry.u1;d[i+23]=entry.v1;
    d[i+24]=entry.padRatio;d[i+25]=entry.page;r.glyphCount++;
  }
  flushBeads(kind){
    this.draw(this.bodies,kind);
    for(const a of this.inkRecords)this.emitInk(...a);
    this.inkRecords.length=0;this.flushInk();
  }
  bead(c,color,x,y,alpha,glow,kind,info=null){
    this.put(this.bodies,x,y,c,this.color(color),alpha,glow,info);
    if(c.ch&&c.ch!==' ')this.inkRecords.push([c,color,x,y,alpha,glow,kind==='jelly'?'jellyInk':'beadGlyph',info]);
  }
  scenery(v){
    const r=this.r,s=r.size,pulse=v.reducedMotion?1:.8+.2*Math.sin(v.now/450);
    const borders=[];
    r.flushRects();r.flushGlyphs();
    for(const c of v.sceneCells){
      const x=r.screenX(c.x),y=r.screenY(c.y);if(!r.visible(x,y))continue;
      const selected=v.selected===c.entity&&(!c.chat||v.selectedCell===c.id),echo=v.echoIds.has(c.id);
      this.bead(c,echo?'#d7efe1':c.color??'#ffffff',x,y,selected?1:echo?pulse:.85,echo?1:0,'scene');
      r.hitGrid.addSceneCell(c.x,c.y,c.id,c.entity);
      if(selected)borders.push([x,y]);
    }
    this.flushBeads('scene');
    for(const [x,y] of borders)r.border(x,y,s,183,247,222,0x55/255);
    r.flushRects();
  }
  hitStatic(v){
    const r=this.r,s=r.size,w=r.width,h=r.height,half=w/2,grid=r.hitGrid,cam=r.cameraX;
    const lo=-2*s,hiX=w+s,hiY=h+s,observed=v.observedFish;
    let order=r.order,glyphCount=r.glyphCount;
    for(let j=0;j<this.visibleRuns.length;j++){
      const info=this.visibleRuns[j],run=info.run,id=run.id;
      if(id===observed)continue;
      const baseX=info.baseX,baseY=info.baseY,face=run.facing,local=info.local,ids=info.ids,glyphs=info.glyphs;
      let sick=v.sickFishIds.has(id)&&!r.sickDrawn.has(id);
      for(let i=0;i<ids.length;i++){
        const y=baseY+local[i*2+1]*s;
        if(y<=lo||y>=hiY)continue;
        let dx=baseX+face*local[i*2];
        if(dx< -500||dx>=500)dx=deltaX(run.x+face*local[i*2],cam);
        const x=dx*s+half;
        if(x<=lo||x>=hiX)continue;
        grid.addFishCell(x,y,s,ids[i],id,order++);
        glyphCount+=glyphs[i];
        if(sick){sick=false;r.sickDrawn.add(id);r.sickPositions.push({x,y});}
      }
    }
    r.order=order;r.glyphCount=glyphCount;
  }
  fish(v){
    const r=this.r,s=r.size,w=r.width,h=r.height,half=w/2;
    this.drawStatic(this.staticLinks,'link',true);
    this.drawStatic(this.staticBodies,'jelly');
    const staticInk=this.staticInk();
    if(staticInk)this.hitStatic(v);
    for(const observed of [false,true]){
      if(observed&&v.observedFish==null)break;
      if(!observed&&staticInk)continue;
      for(const info of this.visibleRuns){
        if((info.run.id===v.observedFish)!==observed)continue;
        const {run,baseX,baseY}=info,face=run.facing,records=info.records;
        let sick=v.sickFishIds.has(run.id)&&!r.sickDrawn.has(run.id);
        for(let index=0;index<records.length;index++){
          const record=records[index],c=record.c,y=baseY+c.y*s;
          if(y<=-2*s||y>=h+s)continue;
          let dx=baseX+face*c.x;
          if(dx< -500||dx>=500)dx=deltaX(run.x+face*c.x,r.cameraX);
          const x=dx*s+half;if(x<=-2*s||x>=w+s)continue;
          if(observed){
            r.rect(x,y,s,s,154,238,224,0x15/255);r.flushRects();
            this.put(this.bodies,x,y,c,record.color,1,record.glow,info);
            if(c.ch&&c.ch!==' ')this.inkRecords.push([c,c.color??'#ffffff',x,y,1,record.glow,'jellyInk',info]);
            this.flushBeads('jelly');r.border(x,y,s,154,238,224,0x77/255);r.flushRects();
          }else if(c.ch&&c.ch!==' '){
            if(staticInk)r.glyphCount++;
            else this.emitInk(c,c.color??'#ffffff',x,y,1,record.glow,'jellyInk',info);
          }
          r.hitGrid.addFishCell(x,y,s,c.id,run.id,r.order++);
          if(sick){sick=false;r.sickDrawn.add(run.id);r.sickPositions.push({x,y});}
        }
      }
      this.flushInk();
    }
  }
  preview(p,c,color,x,y){
    const r=this.r;
    const kind=p.kind??p.type;
    if(kind==='fishPreview'||kind==='fish')this.bead(c,color,x,y,.65,0,'jelly'),this.flushBeads('jelly');
    else if(kind==='beadPreview'||kind==='scene')this.bead(c,color,x,y,.65,0,'scene'),this.flushBeads('scene');
    else r.glyph(c.ch,color,x,y,.65,false,'extruded:preview');
  }
  dispose(){
    this.resources?.dispose();
    this.fishSwim?.clear();this.fishPhases?.clear();this.fishShapes?.clear();this.fishLinks?.clear();
    this.colors?.clear();this.inkCache?.clear();
    for(const name of ['bodies','links','inks','staticBodies','staticLinks','staticInks'])this[name]=null;
    this.runInfos?.splice(0);this.staticStyles?.splice(0);this.staticInkRecords?.splice(0);this.stateData=null;
    this.inkRecords.length=this.visibleRuns.length=0;this.source=this.palette=null;this.r=this.v=null;
  }
}
