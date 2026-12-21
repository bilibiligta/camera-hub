# Equivalent standalone build stage. The canonical pinned build stage is in deploy/docker/Dockerfile.
FROM python:3.11-slim
RUN pip install --no-cache-dir numpy==1.26.4 tflite-runtime==2.14.0 && mkdir /ipc && chown 10001:10001 /ipc
ADD --checksum=sha256:4d8b4a53282dc83ef04e3e7dbc4fbc98082e34e44ed798e16c3a0cdd4c584faf https://storage.googleapis.com/mediapipe-models/audio_classifier/yamnet/float32/1/yamnet.tflite /model.tflite
RUN chmod 444 /model.tflite
COPY worker.py /worker.py
USER 10001:10001
ENV OPENBLAS_NUM_THREADS=1
ENTRYPOINT ["python","-B","/worker.py"]
