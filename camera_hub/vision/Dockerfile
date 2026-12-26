FROM alpine:3.24
RUN apk add --no-cache python3 py3-numpy py3-opencv && \
    mkdir -p /vision && chown 10001:10001 /vision
COPY worker.py /worker.py
USER 10001:10001
ENTRYPOINT ["python3", "-B", "/worker.py"]
